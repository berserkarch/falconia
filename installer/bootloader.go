package installer

import (
	"fmt"
	"os"

	"falconia/config"
	"falconia/data"
)

// InstallBootloader installs the configured bootloader inside the chroot.
func InstallBootloader(cfg *config.InstallConfig, log LineHandler) error {
	switch cfg.Bootloader {
	case "systemd-boot":
		return installSystemdBoot(cfg, log)
	default:
		return installGrub(cfg, log)
	}
}

func installGrub(cfg *config.InstallConfig, log LineHandler) error {
	// Install GRUB package
	if err := pacmanInstall(cfg, log, "grub"); err != nil {
		return err
	}

	if cfg.Firmware == "uefi" {
		if err := pacmanInstall(cfg, log, "efibootmgr"); err != nil {
			return err
		}
	}

	// The edits below append kernel params, so a re-run (on resume) must start
	// from the pristine file rather than the one a previous attempt modified.
	if !cfg.DryRun {
		if err := restoreOrBackup(grubDefault, grubDefaultOrig); err != nil {
			return fmt.Errorf("back up /etc/default/grub: %w", err)
		}
	}

	// Configure /etc/default/grub BEFORE grub-install.
	// This is important because grub-install on Arch reads this file to
	// decide whether to enable cryptodisk support in the core image.

	// Set GRUB timeout
	if err := RunChrootDry(
		cfg,
		log,
		"sed", "-i",
		fmt.Sprintf(`s/^GRUB_TIMEOUT=.*/GRUB_TIMEOUT=%d/`, cfg.GrubTimeout),
		"/etc/default/grub",
	); err != nil {
		return err
	}

	// Build base kernel params: splash + hardware-driven flags.
	baseParams := "quiet splash"
	if cfg.Filesystem == "btrfs" && cfg.PartitionScheme != "manual" {
		// Guided btrfs uses the @ subvolume layout. Without this, the kernel
		// mounts subvolid=5 (top-level) and can't find /sbin/init.
		// Manual mode skips this because we don't create subvolumes there.
		baseParams += " rootflags=subvol=/@"
	}
	if cfg.Hardware.HasNVMe {
		baseParams += " nvme_load=YES"
	}
	for _, gpu := range cfg.Hardware.GPUs {
		if gpu.Vendor == "nvidia" {
			baseParams += " nvidia-drm.modeset=1"
			break
		}
	}
	if !cfg.DryRun {
		err := RunChroot(log, "sed", "-i",
			fmt.Sprintf(`s|^\(GRUB_CMDLINE_LINUX_DEFAULT=".*\)"|\1 %s"|`, baseParams),
			"/etc/default/grub")
		if err != nil {
			log(fmt.Sprintf("Warning: add base params to GRUB cmdline: %v", err))
		}
	} else {
		log(styleGood("[DRY RUN] Would add to GRUB_CMDLINE_LINUX_DEFAULT: ") + baseParams)
	}

	// GRUB sorts kernels by name; put the picked one first, so it is what boots
	// by default. grub-mkconfig ignores this if that kernel is removed later.
	topLevel := "GRUB_TOP_LEVEL=/boot/vmlinuz-" + cfg.Kernel
	if cfg.DryRun {
		log(styleGood("[DRY RUN] Would add to /etc/default/grub: ") + topLevel)
	} else if err := appendLine(grubDefault, topLevel); err != nil {
		return fmt.Errorf("set the default kernel: %w", err)
	}

	if cfg.EncryptDisk {
		// Enable cryptodisk support
		if !cfg.DryRun {
			err := RunChroot(log, "bash", "-c", `grep -q "^#\?GRUB_ENABLE_CRYPTODISK=" /etc/default/grub && sed -i 's/^#\?GRUB_ENABLE_CRYPTODISK=.*/GRUB_ENABLE_CRYPTODISK=y/' /etc/default/grub || echo "GRUB_ENABLE_CRYPTODISK=y" >> /etc/default/grub`)
			if err != nil {
				return fmt.Errorf("enable cryptodisk: %w", err)
			}
		} else {
			log(styleGood("[DRY RUN] Would enable GRUB_ENABLE_CRYPTODISK in /etc/default/grub"))
		}

		var uuid string
		if !cfg.DryRun {
			var err error
			uuid, err = runOutput("blkid", "-s", "UUID", "-o", "value", rootPartition(cfg))
			if err != nil {
				return fmt.Errorf("blkid: %w", err)
			}
		} else {
			uuid = "fake-uuid-1234"
		}
		// dracut reads rd.luks.uuid/rd.luks.name, NOT cryptdevice= (mkinitcpio syntax).
		// rd.luks.name maps the UUID to the /dev/mapper/cryptroot name used by root=.
		cryptParam := fmt.Sprintf(`rd.luks.uuid=%s rd.luks.name=%s=cryptroot rd.luks.key=/crypto_keyfile.bin root=/dev/mapper/cryptroot`, uuid, uuid)
		if !cfg.DryRun {
			err := RunChroot(log, "sed", "-i", fmt.Sprintf(`s|^\(GRUB_CMDLINE_LINUX_DEFAULT=".*\)"|\1 %s"|`, cryptParam), "/etc/default/grub")
			if err != nil {
				return err
			}
		} else {
			log(styleGood("[DRY RUN] Would add rd.luks params to GRUB_CMDLINE_LINUX_DEFAULT"))
		}
	}

	// Now run grub-install
	if cfg.Firmware == "uefi" {
		if err := RunChrootDry(
			cfg,
			log,
			"grub-install",
			"--target=x86_64-efi",
			"--efi-directory=/boot/efi",
			"--bootloader-id=GRUB",
		); err != nil {
			return fmt.Errorf("grub-install (UEFI): %w", err)
		}
		// Install to the standard removable path (EFI/BOOT/BOOTX64.EFI) as well.
		// Many UEFI firmware implementations ignore NVRAM boot entries entirely and
		// only scan the removable fallback path, so this makes the system bootable
		// on that hardware without any manual NVRAM manipulation.
		if err := RunChrootDry(
			cfg,
			log,
			"grub-install",
			"--target=x86_64-efi",
			"--efi-directory=/boot/efi",
			"--bootloader-id=GRUB",
			"--removable",
		); err != nil {
			log(fmt.Sprintf("Warning: grub-install removable fallback: %v", err))
		}
	} else {
		if err := RunChrootDry(
			cfg,
			log,
			"grub-install",
			"--target=i386-pc",
			cfg.Disk,
		); err != nil {
			return fmt.Errorf("grub-install (BIOS): %w", err)
		}
	}

	// If Windows was detected, tell grub-mkconfig to include it via os-prober.
	if cfg.WindowsEFIPath != "" {
		if !cfg.DryRun {
			err := RunChroot(log, "bash", "-c",
				`grep -q "^#\?GRUB_DISABLE_OS_PROBER=" /etc/default/grub `+
					`&& sed -i 's/^#\?GRUB_DISABLE_OS_PROBER=.*/GRUB_DISABLE_OS_PROBER=false/' /etc/default/grub `+
					`|| echo "GRUB_DISABLE_OS_PROBER=false" >> /etc/default/grub`)
			if err != nil {
				log("Warning: enable os-prober for dual-boot: " + err.Error())
			}
		} else {
			log(styleGood("[DRY RUN] Would enable GRUB_DISABLE_OS_PROBER=false for dual-boot"))
		}
	}

	return RunChrootDry(cfg, log, "grub-mkconfig", "-o", "/boot/grub/grub.cfg")
}

func installSystemdBoot(cfg *config.InstallConfig, log LineHandler) error {
	if cfg.Firmware != "uefi" {
		return fmt.Errorf("systemd-boot requires UEFI firmware")
	}

	if !cfg.DryRun && fileExists("/mnt/boot/EFI/systemd/systemd-bootx64.efi") {
		log("systemd-boot already installed on the ESP, skipping bootctl install")
	} else if err := RunChrootDry(cfg, log, "bootctl", "--path=/boot", "install"); err != nil {
		return fmt.Errorf("bootctl install: %w", err)
	}

	// The ESP is mounted at /boot (see ESPMount), so the kernels, initramfs
	// images and microcode are already on it, and updates replace them there.

	var uuid string
	if !cfg.DryRun {
		var err error
		uuid, err = runOutput("blkid", "-s", "UUID", "-o", "value", rootPartition(cfg))
		if err != nil {
			return fmt.Errorf("blkid: %w", err)
		}
	} else {
		uuid = "fake-uuid-1234"
		log(styleGood("[DRY RUN] Would lookup UUID for: ") + rootPartition(cfg))
	}

	var kernelOpts string
	extraParams := "quiet splash"
	if cfg.Filesystem == "btrfs" && cfg.PartitionScheme != "manual" {
		extraParams += " rootflags=subvol=/@"
	}
	if cfg.Hardware.HasNVMe {
		extraParams += " nvme_load=YES"
	}
	for _, gpu := range cfg.Hardware.GPUs {
		if gpu.Vendor == "nvidia" {
			extraParams += " nvidia-drm.modeset=1"
			break
		}
	}
	if cfg.EncryptDisk {
		// No rd.luks.key here: the keyfile is not embedded in the initramfs for
		// systemd-boot (ESP is unencrypted). The crypt module will prompt once.
		kernelOpts = fmt.Sprintf("rd.luks.uuid=%s rd.luks.name=%s=cryptroot root=/dev/mapper/cryptroot rw %s", uuid, uuid, extraParams)
	} else {
		kernelOpts = fmt.Sprintf("root=UUID=%s rw %s", uuid, extraParams)
	}

	for i, kernel := range cfg.Kernels() {
		path := "/boot/loader/entries/" + loaderEntryName(i)
		if cfg.DryRun {
			log(styleGood("[DRY RUN] Would write file: ") + "/mnt" + path + " (" + kernel + ")")
			continue
		}
		if err := writeChroot("/mnt"+path, loaderEntry(cfg, kernel, i > 0, kernelOpts)); err != nil {
			return err
		}
	}

	if !cfg.DryRun {
		// Write /etc/kernel/cmdline so future kernel-install invocations (triggered by
		// kernel package upgrades) generate new boot entries with the correct parameters.
		// Without this file, updated kernels would boot without LUKS/root params.
		os.MkdirAll("/mnt/etc/kernel", 0755)
		if err := writeChroot("/mnt/etc/kernel/cmdline", kernelOpts+"\n"); err != nil {
			log("Warning: could not write /etc/kernel/cmdline: " + err.Error())
		}
	} else {
		log(styleGood("[DRY RUN] Would write file: ") + "/mnt/etc/kernel/cmdline")
	}

	// Windows dual-boot entry for systemd-boot.
	if cfg.WindowsEFIPath != "" {
		windowsEntry := "title   Windows\nefi     /EFI/Microsoft/Boot/bootmgfw.efi\n"
		if !cfg.DryRun {
			if err := writeChroot("/mnt/boot/loader/entries/windows.conf", windowsEntry); err != nil {
				log("Warning: write Windows boot entry: " + err.Error())
			} else {
				log("$ wrote /boot/loader/entries/windows.conf")
			}
		} else {
			log(styleGood("[DRY RUN] Would write: ") + "/mnt/boot/loader/entries/windows.conf")
		}
	}

	loaderConf := fmt.Sprintf("default arch.conf\ntimeout %d\nconsole-mode max\neditor no\n", cfg.GrubTimeout)

	if !cfg.DryRun {
		return writeChroot("/mnt/boot/loader/loader.conf", loaderConf)
	} else {
		log(styleGood("[DRY RUN] Would write file: ") + "/mnt/boot/loader/loader.conf")
		return nil
	}
}

// loaderEntryName names the systemd-boot entry of the i-th kernel.
func loaderEntryName(i int) string {
	if i == 0 {
		return "arch.conf"
	}
	return "arch-fallback.conf"
}

// loaderEntry builds a systemd-boot entry. Paths are relative to the ESP, and
// the microcode initrd must come before the main initramfs.
func loaderEntry(cfg *config.InstallConfig, kernel string, fallback bool, options string) string {
	title := "BerserkArch"
	if fallback {
		title += " (" + kernel + ")"
	}
	entry := fmt.Sprintf("title   %s\nlinux   /vmlinuz-%s\n", title, kernel)
	for _, pkg := range data.ByMicrocode[cfg.Hardware.CPU] {
		entry += fmt.Sprintf("initrd  /%s.img\n", pkg)
	}
	entry += fmt.Sprintf("initrd  /initramfs-%s.img\n", kernel)
	return entry + "options " + options + "\n"
}

const (
	grubDefault     = "/mnt/etc/default/grub"
	grubDefaultOrig = grubDefault + ".falconia-orig"
)

// restoreOrBackup copies backup over path if the backup exists; otherwise it
// saves path as the backup.
func restoreOrBackup(path, backup string) error {
	if fileExists(backup) {
		return copyFile(backup, path)
	}
	return copyFile(path, backup)
}

func appendLine(path, line string) error {
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	if _, err := f.WriteString("\n" + line + "\n"); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

func copyFile(src, dst string) error {
	b, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	return os.WriteFile(dst, b, 0o644)
}

// rootPartition returns the block device path for the root partition.
// Manual mode: the user-picked partition for "/".
// Guided + swap partition: p3 (boot/bios=1, swap=2, root=3).
// Guided otherwise:        p2 (boot/bios=1, root=2).
func rootPartition(cfg *config.InstallConfig) string {
	if cfg.PartitionScheme == "manual" {
		return cfg.MountPoints["/"]
	}
	p := partSuffix(cfg.Disk)
	if cfg.SwapMode == "partition" {
		return cfg.Disk + p + "3"
	}
	return cfg.Disk + p + "2"
}
