package installer

import (
	"fmt"
	"slices"

	"falconia/config"
	"falconia/data"
)

// InstallDrivers installs hardware-specific packages based on the detected
// HardwareProfile: NVIDIA/Broadcom drivers and VM guest tools.
// Each section is a no-op if the relevant hardware was not detected.
func InstallDrivers(cfg *config.InstallConfig, log LineHandler) error {
	if err := installGPUDrivers(cfg, log); err != nil {
		return err
	}
	if err := installWiFiDrivers(cfg, log); err != nil {
		return err
	}
	return installVMTools(cfg, log)
}

func installGPUDrivers(cfg *config.InstallConfig, log LineHandler) error {
	hasNvidia := false
	hasIntel := false

	for _, gpu := range cfg.Hardware.GPUs {
		switch gpu.Vendor {
		case "nvidia":
			if gpu.NvidiaDriver == "" {
				log(fmt.Sprintf("GPU: %s — too old for NVIDIA's packaged drivers, using nouveau", gpu.Model))
				continue
			}
			hasNvidia = true
			key := "nvidia-" + gpu.NvidiaDriver
			if key == "nvidia-open" && !slices.Equal(cfg.Kernels(), []string{"linux"}) {
				// The prebuilt module only fits the stock linux kernel.
				key = "nvidia-open-dkms"
			}
			log(fmt.Sprintf("GPU: %s — installing %s", gpu.Model, key))
			pkgs := data.New().Add(data.ByDriver[key]...).Build()
			if len(pkgs) == 0 {
				log("Warning: no driver package registered for " + key)
				continue
			}
			if err := pacmanInstall(cfg, log, pkgs...); err != nil {
				return fmt.Errorf("install NVIDIA driver: %w", err)
			}
		case "intel":
			hasIntel = true
			log(fmt.Sprintf("GPU: %s — i915 built-in, no extra package needed", gpu.Model))
		case "amd":
			log(fmt.Sprintf("GPU: %s — amdgpu built-in, no extra package needed", gpu.Model))
		}
	}

	// Hybrid Intel + NVIDIA needs nvidia-prime for GPU switching
	if hasNvidia && hasIntel {
		log("Hybrid GPU detected — installing nvidia-prime")
		if err := pacmanInstall(cfg, log, "nvidia-prime"); err != nil {
			log(fmt.Sprintf("Warning: nvidia-prime: %v", err))
		}
	}

	if hasNvidia {
		// Rebuild the initramfs so it picks up the driver's modprobe config,
		// which keeps nouveau from loading first.
		log("Rebuilding initramfs for NVIDIA...")
		if err := buildInitramfs(cfg, log); err != nil {
			log(fmt.Sprintf("Warning: dracut rebuild after NVIDIA: %v", err))
		}
		// Regenerate GRUB config to pick up the new initramfs
		if cfg.Bootloader != "systemd-boot" {
			if err := RunChrootDry(cfg, log, "grub-mkconfig", "-o", "/boot/grub/grub.cfg"); err != nil {
				log(fmt.Sprintf("Warning: grub-mkconfig after NVIDIA: %v", err))
			}
		}
	}

	return nil
}

func installWiFiDrivers(cfg *config.InstallConfig, log LineHandler) error {
	if cfg.Hardware.WiFi != "broadcom" {
		return nil
	}
	key := "broadcom"
	log(fmt.Sprintf("WiFi: Broadcom detected — installing %s", key))
	pkgs := data.ByDriver[key]
	if len(pkgs) == 0 {
		log("Warning: no driver package registered for " + key)
		return nil
	}
	if err := pacmanInstall(cfg, log, pkgs...); err != nil {
		return fmt.Errorf("install Broadcom driver: %w", err)
	}
	return nil
}

func installVMTools(cfg *config.InstallConfig, log LineHandler) error {
	if cfg.Hardware.VM == "none" || cfg.Hardware.VM == "" {
		return nil
	}
	pkgs := data.ByVM[cfg.Hardware.VM]
	if len(pkgs) == 0 {
		return nil
	}
	log(fmt.Sprintf("VM: %s detected — installing guest tools", cfg.Hardware.VM))
	if err := pacmanInstall(cfg, log, pkgs...); err != nil {
		return fmt.Errorf("install VM tools: %w", err)
	}
	// power-profiles-daemon is meaningless inside a VM
	if err := RunChrootDry(cfg, log, "pacman", "-R", "--noconfirm", "power-profiles-daemon"); err != nil {
		log(fmt.Sprintf("Warning: remove power-profiles-daemon: %v", err))
	}
	return nil
}
