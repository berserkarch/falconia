// Package config just contains configs
package config

// Version is falconia's version, set at build time with
// -ldflags "-X falconia/config.Version=<version>".
var Version = "dev"

// HardwareProfile is populated once at startup by installer.DetectHardware()
// and never changes after that.  All installer functions read from it.
type HardwareProfile struct {
	CPU      string // "intel" | "amd" | "other"
	GPUs     []GPUInfo
	WiFi     string // "broadcom" | "other"
	VM       string // "virtualbox" | "vmware" | "kvm" | "qemu" | "hyperv" | "none"
	CPUCores int    // logical CPUs
	RAMBytes int64  // total physical RAM in bytes
	HasNVMe  bool
}

// IsVM reports whether the installer runs in a virtual machine.
func (h HardwareProfile) IsVM() bool { return h.VM != "" && h.VM != "none" }

// GPUInfo describes one graphics adapter found on the system.
type GPUInfo struct {
	Vendor    string // "nvidia" | "amd" | "intel" | "virtual" | "other"
	Model     string // human-readable model name from lspci
	HasDriver bool   // a kernel driver is bound to it in the live system
	// NvidiaDriver is the data.ByDriver key to install: "open" (Turing and
	// newer), "580xx" (Maxwell to Volta), or "" to stay on nouveau.
	NvidiaDriver string
}

// InstallConfig is the single source of truth passed through every step.
// All Phase 1 steps read from and write to this struct.
// Phase 2 installer functions take a *InstallConfig and execute accordingly.
type InstallConfig struct {
	// --- Hardware (auto-detected at startup, never user-set) ---
	Hardware HardwareProfile

	// --- System ---
	Firmware string // "uefi" | "bios"  (auto-detected on startup)

	// --- Disk ---
	Disk            string // e.g. "/dev/sda"
	DiskModel       string // human label e.g. "Samsung SSD 870 (500 GB)"
	PartitionScheme string // "guided" | "manual"
	Filesystem      string // "ext4" | "btrfs" | "xfs"
	SwapMode        string // "none" | "partition" | "file" | "suspend"
	SwapSize        int    // MiB; used for partition/file modes; ignored for suspend (auto-sized to RAM)
	SwapSizeCustom  bool   // the user typed SwapSize; otherwise it is suggested from RAM and disk
	EncryptDisk     bool
	EncryptionPass  string // never logged; saved in the resume state (see installer.State)

	// --- Network ---
	NetworkMode string // "wifi" | "ethernet" | "skip"
	WifiSSID    string
	WifiPass    string // never logged; saved in the resume state

	// --- Locale ---
	Timezone string // e.g. "Asia/Kolkata"
	Locale   string // e.g. "en_US.UTF-8"
	Keymap   string // e.g. "us"

	// --- Identity ---
	Hostname string

	// --- Users ---
	RootPassword string // never logged; saved in the resume state
	Users        []User

	// --- Kernel ---
	Kernel string // "berserk-kernel" | "linux" | "linux-lts" | "linux-zen" | "linux-hardened"

	// --- Desktop ---
	DesktopEnv string // "" (not chosen yet) | "none" | "gnome" | "kde" | "xfce" | "hyprland" | "i3" | "dwm"

	// --- Extra Packages ---
	ExtraPackages []string

	// ExcludePackages are removed from every package list the installer
	// passes to pacstrap/pacman (set with --exclude), e.g. packages that were
	// dropped from the repos or conflict.
	ExcludePackages []string

	// --- Bootloader ---
	Bootloader  string // "grub" | "systemd-boot"
	GrubTimeout int    // seconds (GRUB only)

	// --- Post-install ---
	RankMirrors    bool
	WindowsEFIPath string // non-empty if a Windows installation was detected

	// --- Manual Partitioning ---
	MountPoints map[string]string // mount point -> partition (e.g. "/" -> "/dev/sda3")

	// --- Debugging ---
	DryRun bool
}

// User represents a non-root user to be created.
type User struct {
	Username string
	Password string   // never logged; saved in the resume state
	Shell    string   // "/bin/bash" | "/bin/zsh" | "/bin/fish"
	Groups   []string // e.g. ["wheel", "audio", "video"]
}

// Defaults returns a config pre-filled with sensible defaults.
func Defaults() *InstallConfig {
	return &InstallConfig{
		PartitionScheme: "guided",
		Filesystem:      "ext4",
		SwapMode:        "partition",
		Locale:          "en_US.UTF-8",
		Keymap:          "us",
		Kernel:          "berserk-kernel",
		Bootloader:      "grub",
		GrubTimeout:     5,
		RankMirrors:     true,
		Hostname:        "berserkarch",
		MountPoints:     make(map[string]string),
	}
}

// Kernels returns the kernel packages to install, the one to boot first.
// berserk-kernel comes with stock linux as its fallback.
func (c *InstallConfig) Kernels() []string {
	if c.Kernel == "berserk-kernel" {
		return []string{"berserk-kernel", "linux"}
	}
	return []string{c.Kernel}
}

// ESPMount is where the EFI partition is mounted on the installed system.
// systemd-boot can only read kernels from the ESP, so there it is /boot:
// pacman's hooks then update the kernels it boots. GRUB reads /boot itself.
func (c *InstallConfig) ESPMount() string {
	if c.Bootloader == "systemd-boot" {
		return "/boot"
	}
	return "/boot/efi"
}

// BootloaderOptions returns valid bootloader choices for the detected firmware.
func (c *InstallConfig) BootloaderOptions() []string {
	if c.Firmware == "uefi" {
		return []string{"grub", "systemd-boot"}
	}
	return []string{"grub"}
}
