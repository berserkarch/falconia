#!/usr/bin/env python3
"""Install Berserk Arch in a virtual machine, boot the result and check it.

Usage: vm-check.py <job> <iso>        (jobs are in JOBS below)
Needs: qemu-system-x86_64 with KVM, qemu-img, OVMF, go

1. Boots the ISO with an empty disk and runs falconia's install steps in it
   (vminstall, built from this checkout). The ISO isn't modified: a systemd unit
   that downloads and starts it is passed in as an SMBIOS credential.
2. Boots the disk on its own, through the bootloader falconia installed.
3. Checks the system through qemu-guest-agent, which falconia installs in VMs.
4. Reinstalls the kernels, so pacman's hooks rebuild the boot files, then
   reboots and checks again.

Logs and screenshots go to $OUT (default: ./vm-check-out/<job>), problems to
$REPORT, which install-check.sh sends to Discord. The disk image goes to $WORK.
"""
import base64
import functools
import http.server
import json
import os
import pathlib
import re
import shutil
import socket
import subprocess
import sys
import threading
import time

JOBS = {
    # name: firmware, bootloader, filesystem, swap, LUKS, edition
    "bios-xfce": ("bios", "grub", "ext4", "partition", False, "xfce"),
    "uefi-kde-luks": ("uefi", "grub", "btrfs", "partition", True, "kde"),
    "sdboot-gnome": ("uefi", "systemd-boot", "ext4", "file", False, "gnome"),
    "sdboot-i3-luks": ("uefi", "systemd-boot", "xfs", "none", True, "i3"),
    "uefi-hyprland": ("uefi", "grub", "ext4", "none", False, "hyprland"),
    "bios-dwm-luks": ("bios", "grub", "ext4", "partition", True, "dwm"),
}
# Digits only: a digit that arrives late does nothing in GRUB's menu, where
# letters are commands.
PASSPHRASE = "7391028465"
PASSWORD = "vm-check"
INSTALL_LIMIT = 75 * 60
BOOT_LIMIT = 240

HERE = pathlib.Path(__file__).resolve().parent
FIRMWARE = [  # code, vars: Arch, Ubuntu
    ("/usr/share/edk2/x64/OVMF_CODE.4m.fd", "/usr/share/edk2/x64/OVMF_VARS.4m.fd"),
    ("/usr/share/OVMF/OVMF_CODE_4M.fd", "/usr/share/OVMF/OVMF_VARS_4M.fd"),
]


class Failed(Exception):
    pass


def say(msg):
    print(f"[{time.strftime('%H:%M:%S')}] {msg}", flush=True)


class VM:
    def __init__(self, name, work, out, firmware, extra=()):
        self.name, self.out = name, out
        self.serial = out / f"{name}-serial.log"
        self.qmp_path, self.ga_path = work / "qmp.sock", work / "ga.sock"
        for p in (self.qmp_path, self.ga_path):
            p.unlink(missing_ok=True)
        cmd = [
            "qemu-system-x86_64", "-machine", "q35", "-accel", "kvm", "-cpu", "host",
            "-smp", "4", "-m", os.environ.get("VM_MEMORY", "6144"),
            "-drive", f"file={work}/disk.qcow2,if=virtio,format=qcow2,discard=unmap,cache=unsafe",
            "-nic", "user,model=virtio-net-pci", "-device", "virtio-rng-pci",
            "-vga", "virtio", "-display", "none",
            "-serial", f"file:{self.serial}",
            "-qmp", f"unix:{self.qmp_path},server=on,wait=off",
            "-chardev", f"socket,path={self.ga_path},server=on,wait=off,id=ga",
            "-device", "virtio-serial-pci",
            "-device", "virtserialport,chardev=ga,name=org.qemu.guest_agent.0",
        ]
        if firmware == "uefi":
            code, _ = ovmf()
            cmd += ["-drive", f"if=pflash,format=raw,readonly=on,file={code}",
                    "-drive", f"if=pflash,format=raw,file={work}/vars.fd"]
        self.proc = subprocess.Popen(cmd + list(extra))
        self.qmp_sock = self.connect(self.qmp_path)
        self.qmp_file = self.qmp_sock.makefile("r")
        self.qmp_file.readline()  # greeting
        self.qmp("qmp_capabilities")

    def connect(self, path):
        for _ in range(100):
            if self.proc.poll() is not None:
                raise Failed(f"{self.name}: QEMU did not start")
            s = socket.socket(socket.AF_UNIX)
            try:
                s.connect(str(path))
                return s
            except OSError:
                s.close()
                time.sleep(0.1)
        raise Failed(f"{self.name}: no QEMU socket")

    def qmp(self, command, **args):
        self.qmp_sock.sendall(json.dumps({"execute": command, "arguments": args}).encode() + b"\n")
        while line := self.qmp_file.readline():
            reply = json.loads(line)
            if "error" in reply:
                raise Failed(f"{command}: {reply['error']['desc']}")
            if "return" in reply:
                return reply["return"]
        raise Failed(f"{self.name}: QEMU went away")

    def type(self, text):
        for key in [*text, "ret"]:
            self.qmp("send-key", keys=[{"type": "qcode", "data": key}])
            time.sleep(0.15)

    def screenshot(self, name):
        try:
            self.qmp("screendump", filename=str(self.out / f"{name}.png"), format="png")
        except (Failed, OSError) as e:
            say(f"no screenshot: {e}")

    def agent(self, command, timeout=10, **args):
        """One guest agent call. A new connection each time, resynced, since a
        reboot can leave half a reply behind."""
        s = socket.socket(socket.AF_UNIX)
        s.settimeout(timeout)
        try:
            s.connect(str(self.ga_path))
            f = s.makefile("rb")
            sync = time.monotonic_ns() & 0x7FFFFFFF
            s.sendall(b"\xff" + json.dumps({"execute": "guest-sync", "arguments": {"id": sync}}).encode() + b"\n")
            while True:
                line = f.readline()
                if not line:
                    raise OSError("agent closed the connection")
                try:
                    if json.loads(line.lstrip(b"\xff")).get("return") == sync:
                        break
                except ValueError:
                    continue
            s.sendall(json.dumps({"execute": command, "arguments": args}).encode() + b"\n")
            reply = json.loads(f.readline())
            if "error" in reply:
                raise Failed(f"agent {command}: {reply['error']['desc']}")
            return reply["return"]
        finally:
            s.close()

    def sh(self, script, limit=120):
        """Run a bash script in the guest as root: (exit code, output)."""
        pid = self.agent("guest-exec", path="/bin/bash", arg=["-c", "exec 2>&1\n" + script],
                         **{"capture-output": True})["pid"]
        end = time.monotonic() + limit
        while time.monotonic() < end:
            st = self.agent("guest-exec-status", pid=pid)
            if st["exited"]:
                return st.get("exitcode", -1), base64.b64decode(st.get("out-data", "")).decode(errors="replace")
            time.sleep(1)
        raise Failed(f"{self.name}: a command in the VM took over {limit}s: {script[:80]}")

    def up(self):
        try:
            self.agent("guest-ping", timeout=3)
            return True
        except (OSError, ValueError):
            return False

    def kill(self):
        if self.proc.poll() is None:
            self.proc.kill()
        self.proc.wait()


def ovmf():
    for code, nvram in FIRMWARE:
        if os.path.exists(code):
            return code, nvram
    raise Failed("OVMF not found")


def install(job, iso, work, out):
    firmware, bootloader, fs, swap, luks, edition = JOBS[job]
    www = work / "www"
    www.mkdir()
    subprocess.run(["go", "build", "-buildvcs=false", "-o", www / "vminstall", "./.github/scripts/vminstall"],
                   cwd=HERE.parent.parent, env={**os.environ, "CGO_ENABLED": "0"}, check=True)
    args = f"-disk /dev/vda -desktop {edition} -bootloader {bootloader} -fs {fs} -swap {swap} -password {PASSWORD}"
    if luks:
        args += f" -luks {PASSPHRASE}"
    (www / "run.sh").write_text(f"""#!/bin/bash
cd /root && export HOME=/root
echo "VMINSTALL-START $(cat /version 2>/dev/null)"
curl -fsS http://10.0.2.2:$1/vminstall -o vminstall && chmod +x vminstall && ./vminstall {args} ||
  echo "VMINSTALL-FAILED see the log above"
sync
sleep 2
systemctl poweroff
""")
    handler = functools.partial(http.server.SimpleHTTPRequestHandler, directory=str(www))
    handler.func.log_message = lambda *a: None
    server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), handler)
    threading.Thread(target=server.serve_forever, daemon=True).start()
    port = server.server_address[1]

    unit = f"""[Unit]
Wants=network-online.target
After=network-online.target pacman-init.service
[Service]
Type=oneshot
ExecStart=/bin/bash -c 'curl -fsS --retry 10 --retry-all-errors http://10.0.2.2:{port}/run.sh -o /root/run.sh && exec bash /root/run.sh {port} >/dev/ttyS0 2>&1'
"""
    creds = {
        "systemd.extra-unit.vm-check.service": unit,
        "systemd.unit-dropin.multi-user.target": "[Unit]\nWants=vm-check.service\n",
    }
    smbios = []
    for i, (name, text) in enumerate(creds.items()):
        p = work / f"cred{i}"
        p.write_text(f"io.systemd.credential.binary:{name}={base64.b64encode(text.encode()).decode()}")
        smbios += ["-smbios", f"type=11,path={p}"]

    vm = VM("install", work, out, firmware, ["-cdrom", str(iso), "-boot", "once=d", "-no-reboot", *smbios])
    start, seen = time.monotonic(), 0
    try:
        while vm.proc.poll() is None:
            time.sleep(2)
            text = clean(vm.serial)
            for m in re.findall(r"==> done: .*|VMINSTALL-START.*", text)[seen:]:
                say(m.strip())
                seen += 1
            elapsed = time.monotonic() - start
            if elapsed > 300 and "VMINSTALL-START" not in text:
                vm.screenshot("install-stuck")
                raise Failed("the ISO did not start the install within 5 minutes")
            if elapsed > INSTALL_LIMIT:
                vm.screenshot("install-stuck")
                raise Failed(f"the install did not finish in {INSTALL_LIMIT // 60} minutes")
    finally:
        vm.kill()
        server.shutdown()
    text = clean(vm.serial)
    if "VMINSTALL-OK" not in text:
        why = re.search(r"VMINSTALL-FAILED (.*)", text)
        tail = [l for l in text.splitlines() if re.search(r"error|fail", l, re.I) and "VMINSTALL" not in l][-3:]
        raise Failed(f"install: {why.group(1).strip() if why else 'stopped without a result'} | " + " | ".join(tail))
    say(f"installed in {(time.monotonic() - start) / 60:.0f} min")
    for l in re.findall(r".*(?:Warning: |failed \(non-fatal\)|command failed to execute correctly).*", text):
        say("note: " + l.strip())


def clean(path):
    text = path.read_text(errors="replace") if path.exists() else ""
    return re.sub(r"\x1b\[[0-9;?]*[a-zA-Z]", "", text).replace("\r", "")


def boot(vm, job, label):
    """Wait until the installed system answers, unlocking the disk on the way."""
    _, bootloader, _, _, luks, _ = JOBS[job]
    # GRUB asks once and drops to a rescue shell if the passphrase is wrong, e.g.
    # typed before it was listening. So: start over, and wait longer.
    for wait in (15, 30, 60) if luks else (0,):
        start = time.monotonic()
        if luks:
            time.sleep(wait)
            vm.screenshot(f"{label}-prompt")
            vm.type(PASSPHRASE)
        typed = time.monotonic()
        while time.monotonic() - start < BOOT_LIMIT:
            if vm.proc.poll() is not None:
                raise Failed(f"{label}: the VM stopped while booting")
            if vm.up():
                say(f"{label}: up after {time.monotonic() - start:.0f}s")
                return
            # The initramfs prompt can be retried. With GRUB, one passphrase has
            # to be enough: the keyfile does the rest.
            if luks and bootloader == "systemd-boot" and time.monotonic() - typed > 25:
                vm.type(PASSPHRASE)
                typed = time.monotonic()
            time.sleep(2)
        vm.screenshot(f"{label}-stuck")
        if luks and wait != 60:
            say(f"{label}: no answer, starting over")
            vm.qmp("system_reset")
    raise Failed(f"{label}: the installed system did not come up")


def check(vm, job, label):
    firmware, bootloader, fs, swap, luks, edition = JOBS[job]
    sdboot = bootloader == "systemd-boot"
    # Each check is a bash command that must succeed. What it prints is shown
    # when it fails.
    checks = {
        "boot finished": "timeout 150 systemctl is-system-running --wait; systemctl is-active graphical.target",
        "no failed units": 'f=$(systemctl --failed --no-legend --plain); echo "$f"; '
                           '[[ -z $f ]] || { journalctl -b -p err --no-pager | tail -15; false; }',
        "firmware": ("[[ -d /sys/firmware/efi ]]" if firmware == "uefi" else "[[ ! -d /sys/firmware/efi ]]"),
        "root filesystem": f"findmnt -no FSTYPE,SOURCE,OPTIONS /; [[ $(findmnt -no FSTYPE /) == {fs} ]]",
        "encryption": ("" if luks else "! ") + "lsblk -nro TYPE | grep -qx crypt",
        "swap": "swapon --show --noheadings; " + (
            "! swapon --show=TYPE --noheadings | grep -E 'partition|file' | grep -v zram"
            if swap == "none" else f"swapon --show=TYPE,NAME --noheadings | grep -v zram | grep -q '^{swap}'"),
        "fstab": "findmnt --verify",
        "boots berserk-kernel": "uname -r; [[ $(</usr/lib/modules/$(uname -r)/pkgbase) == berserk-kernel ]]",
        "kernels in /boot are current": "for d in /usr/lib/modules/*/; do [[ -f $d/pkgbase ]] || continue; "
                                        "k=$(<$d/pkgbase); echo $k; cmp $d/vmlinuz /boot/vmlinuz-$k || exit 1; "
                                        "[[ -s /boot/initramfs-$k.img ]] || exit 1; done",
        "bootloader": ("[[ $(findmnt -no FSTYPE /boot) == vfat ]] && bootctl is-installed" if sdboot
                       else "[[ -s /boot/grub/grub.cfg ]]"),
        "login screen": "for i in {1..30}; do for s in $(loginctl list-sessions --no-legend | awk '{print $1}'); do "
                        "[[ $(loginctl show-session $s -p Class --value) == greeter ]] && exit 0; done; sleep 2; done; "
                        "loginctl list-sessions; systemctl status display-manager --no-pager | tail -15; exit 1",
        "user": "id tester; passwd -S tester; id -nG tester | grep -qw wheel && "
                "[[ $(passwd -S tester) == 'tester P '* && $(getent passwd tester) == *:/bin/zsh ]]",
        "install marker": f"cat /etc/berserkarch/install; grep -qx 'EDITION=\"{edition}\"' /etc/berserkarch/install",
        "network": "curl -fsSI --max-time 20 --retry 3 https://archlinux.org >/dev/null",
        "no installer leftovers": "! ls -d /var/lib/falconia /boot/falconia-resume.json /boot/efi/falconia-resume.json 2>/dev/null",
    }
    problems = []
    for name, script in checks.items():
        code, text = vm.sh(script, limit=200)
        say(f"{'PASS' if code == 0 else 'FAIL'}  {label}: {name}")
        if code:
            print(text, flush=True)
            problems.append(f"{label}, {name}: {' / '.join(text.split(chr(10))[:4])[:400]}")
    _, log = vm.sh("journalctl -b --no-pager | tail -c 3000000")
    (vm.out / f"{label}-journal.log").write_text(log)
    vm.screenshot(f"{label}-login")
    return problems


def update_kernels(vm):
    """What a kernel update does: pacman replaces the kernels and runs the hooks."""
    code, text = vm.sh("""
before=$(stat -c %Y /boot/initramfs-*.img | sort -n | tail -1)
pacman -Syu --noconfirm && pacman -S --noconfirm berserk-kernel linux || exit 1
for i in /boot/initramfs-{berserk-kernel,linux}.img; do
  (( $(stat -c %Y $i) > before )) || { echo "NOT REBUILT: $i"; exit 1; }
done
sync""", limit=1200)
    (vm.out / "kernel-update.log").write_text(text)
    if code or "command failed to execute correctly" in text:
        lines = [l for l in text.splitlines() if re.search(r"error|fail|NOT REBUILT", l, re.I)]
        raise Failed("kernel update: " + " | ".join(lines[-4:] or text.splitlines()[-4:]))
    say("kernels reinstalled")


def main():
    if len(sys.argv) != 3 or sys.argv[1] not in JOBS:
        sys.exit(f"{__doc__}\nJobs: {' '.join(JOBS)}")
    job, iso = sys.argv[1], pathlib.Path(sys.argv[2]).resolve()
    out = pathlib.Path(os.environ.get("OUT", f"vm-check-out/{job}")).resolve()
    work = pathlib.Path(os.environ.get("WORK", out / "work")).resolve()
    report = pathlib.Path(os.environ.get("REPORT", out / "report.txt"))
    out.mkdir(parents=True, exist_ok=True)
    if work.exists() and not (work / "disk.qcow2").exists() and any(work.iterdir()):
        sys.exit(f"{work} is not a vm-check work dir")
    shutil.rmtree(work, ignore_errors=True)
    work.mkdir(parents=True)

    problems, vm = [], None
    try:
        subprocess.run(["qemu-img", "create", "-q", "-f", "qcow2", work / "disk.qcow2", "40G"], check=True)
        if JOBS[job][0] == "uefi":
            shutil.copyfile(ovmf()[1], work / "vars.fd")
        install(job, iso, work, out)
        say(f"disk image: {(work / 'disk.qcow2').stat().st_blocks * 512 / 2**30:.1f} GiB")
        vm = VM("installed", work, out, JOBS[job][0])
        boot(vm, job, "first-boot")
        problems += check(vm, job, "first-boot")
        update_kernels(vm)
        vm.sh("systemd-run --on-active=2 systemctl reboot")
        for _ in range(90):
            time.sleep(1)
            if not vm.up():
                break
        else:
            raise Failed("the installed system did not reboot")
        boot(vm, job, "second-boot")
        problems += check(vm, job, "second-boot")
    except (Failed, OSError, subprocess.CalledProcessError) as e:
        problems.append(str(e))
        if vm and vm.proc.poll() is None:
            vm.screenshot("failed")
    finally:
        if vm:
            vm.kill()
        shutil.rmtree(work, ignore_errors=True)
    for p in problems:
        say("PROBLEM: " + p)
    if problems:
        with open(report, "a") as f:
            f.writelines(p.replace("\n", " ") + "\n" for p in problems)
        sys.exit(1)
    say(f"{job}: everything passed")


if __name__ == "__main__":
    main()
