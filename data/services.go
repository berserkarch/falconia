package data

import "slices"

// Enable is the complete list of systemd units to enable (see EnableFor).
// Each is attempted unconditionally — if the unit doesn't exist because the
// package wasn't installed, systemctl enable fails silently (warning only).
var Enable = []string{
	// Core system
	"NetworkManager",
	"systemd-timesyncd",
	"power-profiles-daemon",
	"fstrim.timer",
	"auditd",
	"bluetooth", // bluez is in CommonDE; the Berserker, KDE, XFCE and GNOME panels need it running

	// Display managers — only the installed one will succeed
	"sddm",
	"gdm",
	"lightdm",

	// User-installed services — succeed only if the package was selected
	"sshd",
	"cups",
	"docker.socket", // starts dockerd on first use instead of at boot
	"tailscaled",
	"avahi-daemon",
	"tlp",
	"ufw",
	"firewalld",
	"snapd.socket",

	// NVIDIA — succeeds only if nvidia/nvidia-open was installed
	"nvidia-persistenced",

	// VM guest tools — succeed only inside the matching hypervisor
	"vboxservice",
	"vmtoolsd",
	"vmware-vmblock-fuse",
	"qemu-guest-agent",
	"spice-vdagentd",
	"hv_kvp_daemon",
	"hv_vss_daemon",
}

// notInVM are units from Enable that are left off in virtual machines.
var notInVM = []string{
	"bluetooth", // no adapter there; the panels just show Bluetooth as off
}

// EnableFor returns the units to enable, on metal or in a VM.
func EnableFor(vm bool) []string {
	if !vm {
		return Enable
	}
	var units []string
	for _, u := range Enable {
		if !slices.Contains(notInVM, u) {
			units = append(units, u)
		}
	}
	return units
}

// Disable is the complete list of systemd units to disable on every install.
var Disable = []string{
	"pacman-init", // live-ISO only, must not run on installed system
}

// DefaultUserGroups are added to every non-root user created by the installer.
// wheel is prepended separately when the user opts into sudo.
var DefaultUserGroups = []string{
	"audio",
	"video",
	"storage",
	"input",
	"sys",
	"rfkill",
	"docker",
	"wireshark",
	"uucp",
	"tty",
	"plugdev",
	"libvirt",
	"kvm",
}
