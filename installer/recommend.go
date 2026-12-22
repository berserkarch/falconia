package installer

import (
	"fmt"

	"falconia/config"
)

// ramGiB rounds to the nearest GiB: the kernel reports a little less than
// what's installed, so a 4 GB machine shows about 3.8.
func ramGiB(hw config.HardwareProfile) int {
	return int((hw.RAMBytes + 1<<29) >> 30)
}

// HasRealGPU reports whether a physical card is present: always the case on
// metal with a GPU, and in a VM only when one is passed through.
func HasRealGPU(hw config.HardwareProfile) bool {
	for _, g := range hw.GPUs {
		if g.Vendor != "virtual" {
			return true
		}
	}
	return false
}

// hasWorkingGPU reports whether a physical card has a driver, either one the
// live system uses or an NVIDIA one the installer will add.
func hasWorkingGPU(hw config.HardwareProfile) bool {
	for _, g := range hw.GPUs {
		if g.Vendor != "virtual" && (g.HasDriver || g.NvidiaDriver != "") {
			return true
		}
	}
	return false
}

// HasDedicatedGPU reports whether there's an NVIDIA card, or an AMD card next to
// another GPU. A lone AMD GPU may be integrated, so it doesn't count.
func HasDedicatedGPU(hw config.HardwareProfile) bool {
	amd, physical := false, 0
	for _, g := range hw.GPUs {
		if g.Vendor == "nvidia" {
			return true
		}
		if g.Vendor != "virtual" {
			physical++
		}
		amd = amd || g.Vendor == "amd"
	}
	return amd && physical > 1
}

// RecommendDesktop picks an edition for the machine and says why. The limits
// are estimates (PERFORMANCE-PLAN.md) until every edition is measured.
func RecommendDesktop(hw config.HardwareProfile) (desktop, reason string) {
	ram := ramGiB(hw)
	small := ram < 4 || hw.CPUCores <= 2
	size := fmt.Sprintf("%d GB RAM, %d cores", ram, hw.CPUCores)

	switch {
	case hw.IsVM() && !HasRealGPU(hw):
		if small {
			return "dwm", "VM, " + size
		}
		return "i3", "VM, " + size
	case !hasWorkingGPU(hw):
		if small {
			return "dwm", "no working graphics driver, " + size
		}
		return "i3", "no working graphics driver, " + size
	case ram < 4:
		return "dwm", size
	case ram < 8:
		return "i3", size
	default:
		return "xfce", size
	}
}

// DesktopNote returns a caution about running desktop on this machine, or "".
func DesktopNote(hw config.HardwareProfile, desktop string) string {
	switch desktop {
	case "none", "dwm", "i3":
		return ""
	}
	if hw.IsVM() && !HasRealGPU(hw) {
		return "may lag in a VM, depending on your host's graphics"
	}
	if desktop == "hyprland" {
		for _, g := range hw.GPUs {
			if g.Vendor == "nvidia" && g.NvidiaDriver != "open" {
				return "an X11 desktop works better on this NVIDIA card"
			}
		}
	}
	return ""
}

// SuggestSwapMiB suggests a swap size: as much as the RAM, between 2 and
// 8 GiB, but never more than a tenth of the disk (1 GiB at least). A size of 0
// means unknown.
func SuggestSwapMiB(ramBytes, diskBytes int64) int {
	const gib = 1024
	size := int((ramBytes+1<<29)>>30) * gib
	if ramBytes <= 0 {
		size = 4 * gib
	}
	size = min(max(size, 2*gib), 8*gib)
	if diskBytes > 0 {
		tenth := int(diskBytes>>30) / 10 * gib
		size = min(size, max(tenth, gib))
	}
	return size
}
