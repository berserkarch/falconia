package installer

import (
	"falconia/config"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

// PartitionDisk wipes and partitions cfg.Disk according to firmware and scheme.
func PartitionDisk(cfg *config.InstallConfig, log LineHandler) error {
	if cfg.PartitionScheme == "manual" {
		log(styleGood("[INFO] Using manual partitioning, skipping automatic partition creation"))
		return nil
	}
	disk := cfg.Disk

	// A previous attempt may still hold the disk (mounts, swap, open LUKS).
	ReleaseDisk(cfg, log)

	// Wipe existing signatures
	if err := RunDry(cfg, log, "wipefs", "-a", disk); err != nil {
		return fmt.Errorf("wipefs: %w", err)
	}

	if cfg.Firmware == "uefi" {
		if err := partitionUEFI(cfg, log); err != nil {
			return err
		}
	} else {
		if err := partitionBIOS(cfg, log); err != nil {
			return err
		}
	}

	// Re-read partition table and wait for udev to create the new device nodes.
	// Without this, mkfs may run against stale nodes (e.g. an old LUKS partition)
	// before the kernel has seen the new layout.
	if !cfg.DryRun {
		_ = Run(log, "partprobe", disk)
		_ = Run(log, "udevadm", "settle")
	} else {
		log(styleGood("[DRY RUN] Would execute: ") + "partprobe " + disk + " && udevadm settle")
	}
	return nil
}

// partitionUEFI creates:
//
//	sdX1 – 512MiB EFI System (FAT32), or 1GiB for systemd-boot
//	sdX2 – SwapSize MiB Linux swap  (if SwapMode == "partition")
//	sdX3 – remainder Linux filesystem  (sdX2 when no swap partition)
func partitionUEFI(cfg *config.InstallConfig, log LineHandler) error {
	disk := cfg.Disk

	espEnd := 513
	if cfg.ESPMount() == "/boot" {
		espEnd = 1025 // holds the kernels and their initramfs images
	}
	next := fmt.Sprintf("%dMiB", espEnd)

	cmds := [][]string{
		{"parted", "-s", disk, "mklabel", "gpt"},
		{"parted", "-s", disk, "mkpart", "ESP", "fat32", "1MiB", next},
		{"parted", "-s", disk, "set", "1", "esp", "on"},
	}

	if cfg.SwapMode == "partition" {
		swapEnd := fmt.Sprintf("%dMiB", espEnd+cfg.SwapSize)
		cmds = append(cmds,
			[]string{"parted", "-s", disk, "mkpart", "swap", "linux-swap",
				next, swapEnd},
		)
		next = swapEnd
	}

	cmds = append(cmds,
		[]string{"parted", "-s", disk, "mkpart", "root", cfg.Filesystem, next, "100%"},
	)

	for _, c := range cmds {
		if err := RunDry(cfg, log, c[0], c[1:]...); err != nil {
			return err
		}
	}
	return nil
}

// partitionBIOS creates:
//
//	sdX1 – 1MiB BIOS boot (no fs)
//	sdX2 – SwapSize MiB Linux swap  (if SwapMode == "partition")
//	sdX3 – remainder Linux filesystem  (sdX2 when no swap partition)
func partitionBIOS(cfg *config.InstallConfig, log LineHandler) error {
	disk := cfg.Disk

	cmds := [][]string{
		{"parted", "-s", disk, "mklabel", "msdos"},
		{"parted", "-s", disk, "mkpart", "primary", "1MiB", "2MiB"},
		{"parted", "-s", disk, "set", "1", "bios_grub", "on"},
	}

	next := "2MiB"

	if cfg.SwapMode == "partition" {
		swapEnd := fmt.Sprintf("%dMiB", 2+cfg.SwapSize)
		cmds = append(cmds,
			[]string{"parted", "-s", disk, "mkpart", "primary", "linux-swap", next, swapEnd},
		)
		next = swapEnd
	}

	cmds = append(cmds,
		[]string{"parted", "-s", disk, "mkpart", "primary", next, "100%"},
	)

	for _, c := range cmds {
		if err := RunDry(cfg, log, c[0], c[1:]...); err != nil {
			return err
		}
	}
	return nil
}

// partSuffix returns the partition suffix for a given disk.
// NVMe devices use "p" (e.g. nvme0n1p1), others use nothing (e.g. sda1).
func partSuffix(disk string) string {
	// nvme/mmcblk devices need a "p" before partition number
	for _, prefix := range []string{"/dev/nvme", "/dev/mmcblk"} {
		if len(disk) > len(prefix) && disk[:len(prefix)] == prefix {
			return "p"
		}
	}
	return ""
}

// FormatDisks mkfs's each partition according to config.
func FormatDisks(cfg *config.InstallConfig, log LineHandler) error {
	// A previous attempt may still hold the partitions (mounts, swap, open LUKS).
	ReleaseDisk(cfg, log)

	if cfg.PartitionScheme == "manual" {
		if err := checkESPSize(cfg); err != nil {
			return err
		}
		for mnt, part := range cfg.MountPoints {
			var mkfsCmd []string
			if mnt == "/boot/efi" {
				mkfsCmd = []string{"mkfs.fat", "-F32", part}
			} else if mnt == "swap" {
				mkfsCmd = []string{"mkswap", part}
			} else {
				switch cfg.Filesystem {
				case "btrfs":
					mkfsCmd = []string{"mkfs.btrfs", "-f", part}
				case "xfs":
					mkfsCmd = []string{"mkfs.xfs", "-f", part}
				default: // ext4
					mkfsCmd = []string{"mkfs.ext4", "-F", part}
				}
			}
			if err := RunDry(cfg, log, mkfsCmd[0], mkfsCmd[1:]...); err != nil {
				return fmt.Errorf("format %s (%s): %w", mnt, part, err)
			}
		}
		return nil
	}

	disk := cfg.Disk
	p := partSuffix(disk)

	if cfg.Firmware == "uefi" {
		// EFI partition
		if err := RunDry(cfg, log, "mkfs.fat", "-F32", disk+p+"1"); err != nil {
			return fmt.Errorf("format EFI: %w", err)
		}
	}

	rootPart := rootPartition(cfg)
	swapPart := disk + p + "2"

	if cfg.SwapMode == "partition" {
		if err := RunDry(cfg, log, "mkswap", swapPart); err != nil {
			return fmt.Errorf("mkswap: %w", err)
		}
	}

	var mkfsCmd []string

	if cfg.EncryptDisk {
		log("Encrypting root partition with LUKS...")
		if !cfg.DryRun {
			// Pass passphrase via stdin without a trailing newline.
			// cryptsetup -d - reads stdin until EOF and stores every byte as the key.
			// If a newline is included here it becomes part of the key, but the boot-time
			// password prompt strips Enter before sending to cryptsetup open → mismatch.
			if err := runWithStdin(log, strings.NewReader(cfg.EncryptionPass),
				"cryptsetup", "-q", "luksFormat", "--type", "luks1", rootPart, "-d", "-"); err != nil {
				return fmt.Errorf("luksFormat: %w", err)
			}
			if err := runWithStdin(log, strings.NewReader(cfg.EncryptionPass),
				"cryptsetup", "open", rootPart, "cryptroot", "-d", "-"); err != nil {
				return fmt.Errorf("luksOpen: %w", err)
			}
		} else {
			log(styleGood("[DRY RUN] Would execute: ") + "cryptsetup luksFormat " + rootPart)
			log(styleGood("[DRY RUN] Would execute: ") + "cryptsetup open " + rootPart + " cryptroot")
		}
		rootPart = "/dev/mapper/cryptroot"
	}

	if cfg.Filesystem == "btrfs" {
		if err := RunDry(cfg, log, "mkfs.btrfs", "-f", rootPart); err != nil {
			return fmt.Errorf("format root: %w", err)
		}
		return createBtrfsSubvols(cfg, log, rootPart)
	}

	switch cfg.Filesystem {
	case "xfs":
		mkfsCmd = []string{"mkfs.xfs", "-f", rootPart}
	default: // ext4
		mkfsCmd = []string{"mkfs.ext4", "-F", rootPart}
	}

	if err := RunDry(cfg, log, mkfsCmd[0], mkfsCmd[1:]...); err != nil {
		return fmt.Errorf("format root: %w", err)
	}
	return nil
}

// MountDisks mounts the partitions under /mnt.
func MountDisks(cfg *config.InstallConfig, log LineHandler) error {
	if cfg.PartitionScheme == "manual" {
		// Always mount root first
		if rootPart, ok := cfg.MountPoints["/"]; ok {
			if err := mountOnce(cfg, log, "/mnt", rootPart); err != nil {
				return fmt.Errorf("mount root: %w", err)
			}
		} else {
			return fmt.Errorf("manual partitioning: root (/) partition not found")
		}

		// Mount others
		for mnt, part := range cfg.MountPoints {
			if mnt == "/" || mnt == "swap" {
				continue
			}
			if mnt == "/boot/efi" {
				mnt = cfg.ESPMount()
			}
			fullMnt := "/mnt" + mnt
			if !cfg.DryRun {
				if err := os.MkdirAll(fullMnt, 0755); err != nil {
					return fmt.Errorf("mkdir %s: %w", mnt, err)
				}
			} else {
				log(styleGood("[DRY RUN] Would execute: ") + "mkdir -p " + fullMnt)
			}
			if err := mountOnce(cfg, log, fullMnt, part, mountOpts(mnt)...); err != nil {
				return fmt.Errorf("mount %s: %w", mnt, err)
			}
		}

		// Swap
		if swapPart, ok := cfg.MountPoints["swap"]; ok {
			if err := swaponOnce(cfg, log, swapPart); err != nil {
				return fmt.Errorf("swapon: %w", err)
			}
		}
		return nil
	}

	disk := cfg.Disk
	p := partSuffix(disk)

	rootPart := rootPartition(cfg)
	swapPart := disk + p + "2"

	if cfg.EncryptDisk {
		rootPart = "/dev/mapper/cryptroot"
	}

	// Mount root (btrfs uses subvolumes; others plain mount)
	if cfg.Filesystem == "btrfs" {
		if err := mountBtrfsSubvols(cfg, log, rootPart); err != nil {
			return err
		}
	} else {
		if err := mountOnce(cfg, log, "/mnt", rootPart); err != nil {
			return fmt.Errorf("mount root: %w", err)
		}
	}

	// Mount EFI
	if cfg.Firmware == "uefi" {
		efiMount := "/mnt" + cfg.ESPMount()
		if !cfg.DryRun {
			if err := os.MkdirAll(efiMount, 0755); err != nil {
				return fmt.Errorf("mkdir efi: %w", err)
			}
		} else {
			log(styleGood("[DRY RUN] Would execute: ") + "mkdir -p " + efiMount)
		}
		if err := mountOnce(cfg, log, efiMount, disk+p+"1", mountOpts(cfg.ESPMount())...); err != nil {
			return fmt.Errorf("mount EFI: %w", err)
		}
	}

	// Enable swap partition (swap file is handled by SetupSwap)
	if cfg.SwapMode == "partition" {
		if err := swaponOnce(cfg, log, swapPart); err != nil {
			return fmt.Errorf("swapon: %w", err)
		}
	}

	return nil
}

// mountOpts returns the mount arguments for mount point mnt; genfstab carries
// them over to the installed system. FAT has no permissions, so an ESP that
// holds the initramfs is made readable by root only.
func mountOpts(mnt string) []string {
	if mnt == "/boot" {
		return []string{"-o", "umask=0077"}
	}
	return nil
}

// checkESPSize refuses a hand-picked EFI partition too small to hold the
// kernels systemd-boot needs there, before anything is formatted.
func checkESPSize(cfg *config.InstallConfig) error {
	const minMiB = 400
	part := cfg.MountPoints["/boot/efi"]
	if cfg.DryRun || part == "" || cfg.ESPMount() != "/boot" {
		return nil
	}
	size := BlockDeviceBytes(part)
	if size > 0 && size>>20 < minMiB {
		return fmt.Errorf("%s is %d MiB, but systemd-boot keeps the kernels on the EFI partition and needs at least %d MiB: use a larger one, or GRUB", part, size>>20, minMiB)
	}
	return nil
}

// BlockDeviceBytes returns the size of a disk or partition, 0 if unknown.
func BlockDeviceBytes(dev string) int64 {
	if real, err := filepath.EvalSymlinks(dev); err == nil {
		dev = real
	}
	b, err := os.ReadFile(filepath.Join("/sys/class/block", filepath.Base(dev), "size"))
	if err != nil {
		return 0
	}
	sectors, err := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
	if err != nil {
		return 0
	}
	return sectors * 512 // sysfs always counts 512-byte sectors
}

// mountOnce mounts dev at target with optional extra mount args, unless
// target is already a mountpoint (e.g. when resuming an install).
func mountOnce(cfg *config.InstallConfig, log LineHandler, target, dev string, opts ...string) error {
	if !cfg.DryRun && isMountpoint(target) {
		log("Already mounted: " + target)
		return nil
	}
	args := append(opts, dev, target)
	return RunDry(cfg, log, "mount", args...)
}

// swaponOnce enables swap on path unless it is already active.
func swaponOnce(cfg *config.InstallConfig, log LineHandler, path string) error {
	if !cfg.DryRun && swapActive(path) {
		log("Swap already active: " + path)
		return nil
	}
	return RunDry(cfg, log, "swapon", path)
}

func isMountpoint(path string) bool {
	return exec.Command("mountpoint", "-q", path).Run() == nil
}

// swapActive reports whether path (a device or swap file) is listed in /proc/swaps.
func swapActive(path string) bool {
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		resolved = path
	}
	data, err := os.ReadFile("/proc/swaps")
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(data), "\n") {
		if fields := strings.Fields(line); len(fields) > 0 && fields[0] == resolved {
			return true
		}
	}
	return false
}

const cryptrootMapper = "/dev/mapper/cryptroot"

// OpenLuks unlocks the root partition as cryptroot unless it is already open.
func OpenLuks(cfg *config.InstallConfig, log LineHandler) error {
	if cfg.DryRun {
		log(styleGood("[DRY RUN] Would execute: ") + "cryptsetup open " + rootPartition(cfg) + " cryptroot")
		return nil
	}
	if _, err := os.Stat(cryptrootMapper); err == nil {
		log("LUKS already open: " + cryptrootMapper)
		return nil
	}
	return runWithStdin(log, strings.NewReader(cfg.EncryptionPass),
		"cryptsetup", "open", rootPartition(cfg), "cryptroot", "-d", "-")
}

// swapoffTarget disables swap living on the install target (the swap
// partition or /mnt/swapfile), leaving the live system's own swap (e.g. zram)
// alone.
func swapoffTarget(cfg *config.InstallConfig, log LineHandler) {
	targets := []string{"/mnt/swapfile"}
	if dev := partitionRoles(cfg)["swap"]; dev != "" {
		targets = append(targets, dev)
	}
	for _, t := range targets {
		if cfg.DryRun {
			log(styleGood("[DRY RUN] Would execute: ") + "swapoff " + t)
		} else if swapActive(t) {
			_ = Run(log, "swapoff", t)
		}
	}
}

// ReleaseDisk undoes whatever a previous, interrupted attempt left behind so
// the disk can be partitioned, formatted or resumed. Errors are ignored: when
// nothing is held there is simply nothing to release.
func ReleaseDisk(cfg *config.InstallConfig, log LineHandler) {
	if cfg.DryRun {
		return
	}
	if isMountpoint("/mnt") || fileExists(cryptrootMapper) {
		log("Releasing mounts and devices left by a previous attempt...")
		_ = Cleanup(cfg, log)
	}
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// createBtrfsSubvols mounts dev at /mnt, creates the standard subvolume layout,
// then unmounts. MountDisks re-mounts each subvolume with the proper options.
func createBtrfsSubvols(cfg *config.InstallConfig, log LineHandler, dev string) error {
	if err := RunDry(cfg, log, "mount", dev, "/mnt"); err != nil {
		return fmt.Errorf("mount btrfs for subvol creation: %w", err)
	}
	for _, sv := range []string{"@", "@home", "@cache", "@log"} {
		if err := RunDry(cfg, log, "btrfs", "subvolume", "create", "/mnt/"+sv); err != nil {
			_ = Run(log, "umount", "/mnt")
			return fmt.Errorf("create subvol %s: %w", sv, err)
		}
	}
	if err := RunDry(cfg, log, "umount", "/mnt"); err != nil {
		return fmt.Errorf("umount btrfs after subvol creation: %w", err)
	}
	return nil
}

const btrfsMountOpts = "compress=zstd,noatime"

// mountBtrfsSubvols mounts each btrfs subvolume under /mnt with zstd
// compression and noatime.
func mountBtrfsSubvols(cfg *config.InstallConfig, log LineHandler, dev string) error {
	if err := mountOnce(cfg, log, "/mnt", dev, "-o", "subvol=/@,"+btrfsMountOpts); err != nil {
		return fmt.Errorf("mount btrfs @: %w", err)
	}

	type subvol struct {
		name string
		path string
	}
	subvols := []subvol{
		{"@home", "/mnt/home"},
		{"@cache", "/mnt/var/cache"},
		{"@log", "/mnt/var/log"},
	}
	for _, sv := range subvols {
		if !cfg.DryRun {
			if err := os.MkdirAll(sv.path, 0o755); err != nil {
				return fmt.Errorf("mkdir %s: %w", sv.path, err)
			}
		} else {
			log(styleGood("[DRY RUN] Would execute: ") + "mkdir -p " + sv.path)
		}
		if err := mountOnce(cfg, log, sv.path, dev, "-o", "subvol=/"+sv.name+","+btrfsMountOpts); err != nil {
			return fmt.Errorf("mount btrfs %s: %w", sv.name, err)
		}
	}
	return nil
}

// Cleanup unmounts everything under /mnt, disables the target's swap and
// closes LUKS.
func Cleanup(cfg *config.InstallConfig, log LineHandler) error {
	swapoffTarget(cfg, log)
	err := RunDry(cfg, log, "umount", "-R", "/mnt")
	if err != nil && !cfg.DryRun {
		// Something (e.g. a gpg-agent started inside the chroot) still holds a
		// mount; detach lazily so the disk is released once it exits.
		err = Run(log, "umount", "-R", "-l", "/mnt")
	}
	if (cfg.DryRun && cfg.EncryptDisk) || (!cfg.DryRun && fileExists(cryptrootMapper)) {
		_ = RunDry(cfg, log, "cryptsetup", "close", "cryptroot")
	}
	return err
}
