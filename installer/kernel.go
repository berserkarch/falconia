package installer

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"falconia/config"
)

const targetModules = "/mnt/usr/lib/modules"

// kernelVersion returns the version (the directory name under modulesDir) of
// the installed kernel package pkg. Several kernels can be installed at once,
// so it's matched through the pkgbase file every kernel package ships.
func kernelVersion(modulesDir, pkg string) (string, error) {
	files, err := filepath.Glob(filepath.Join(modulesDir, "*", "pkgbase"))
	if err != nil {
		return "", err
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			return "", err
		}
		if strings.TrimSpace(string(b)) == pkg {
			return filepath.Base(filepath.Dir(f)), nil
		}
	}
	return "", fmt.Errorf("kernel %s is not installed in %s", pkg, modulesDir)
}

// buildInitramfs builds /boot/initramfs-<kernel>.img for every installed
// kernel. The names match dracut's own pacman hook, which rebuilds them on
// kernel updates.
func buildInitramfs(cfg *config.InstallConfig, log LineHandler) error {
	for _, kernel := range cfg.Kernels() {
		image := "/boot/initramfs-" + kernel + ".img"
		if cfg.DryRun {
			log(styleGood("[DRY RUN] Would execute: ") + "dracut --force " + image + " <version of " + kernel + ">")
			continue
		}
		kver, err := kernelVersion(targetModules, kernel)
		if err != nil {
			return err
		}
		if err := RunChroot(log, "dracut", "--force", image, kver); err != nil {
			return fmt.Errorf("dracut (%s): %w", kernel, err)
		}
	}
	return nil
}
