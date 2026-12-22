package installer

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"falconia/config"
	"falconia/data"
)

// InstallDesktop installs the chosen DE and its display manager.
func InstallDesktop(cfg *config.InstallConfig, log LineHandler) error {
	if cfg.DesktopEnv == "none" {
		log("No desktop environment selected, skipping.")
		return nil
	}

	pkgs := data.New().
		Add(data.CommonDE...).
		AddMap(data.ByDE, cfg.DesktopEnv).
		Build()
	if len(pkgs) == 0 {
		return nil
	}

	return pacmanInstall(cfg, log, pkgs...)
}

// InstallPackages installs user-selected extra packages.
func InstallPackages(cfg *config.InstallConfig, log LineHandler) error {
	pkgs := data.New().Add(cfg.ExtraPackages...).Build()
	if len(pkgs) == 0 {
		log("No extra packages selected, skipping.")
		return nil
	}

	return pacmanInstall(cfg, log, pkgs...)
}

// PostInstallCleanup performs final housekeeping on the installed system.
func PostInstallCleanup(cfg *config.InstallConfig, log LineHandler) error {
	// Replace the live system's machine ID with a fresh one for the new install.
	if err := RunChrootDry(cfg, log, "systemd-machine-id-setup"); err != nil {
		log("Warning: systemd-machine-id-setup: " + err.Error())
	}

	// Delete .pacnew files left behind when pacstrap writes config files that
	// already exist (usually because we copied them from the live environment).
	if !cfg.DryRun {
		if err := Run(log, "find", "/mnt", "-name", "*.pacnew", "-delete"); err != nil {
			log("Warning: .pacnew cleanup: " + err.Error())
		}
	} else {
		log(styleGood("[DRY RUN] Would remove: ") + "*.pacnew files under /mnt")
	}

	// Enable persistent journal storage so logs survive reboots.
	confDir := "/mnt/etc/systemd/journald.conf.d"
	if !cfg.DryRun {
		if err := os.MkdirAll(confDir, 0o755); err != nil {
			log("Warning: create journald.conf.d: " + err.Error())
			return nil
		}
		if err := writeChroot(confDir+"/00-persistence.conf", "[Journal]\nStorage=persistent\n"); err != nil {
			log("Warning: write journald persistence config: " + err.Error())
		} else {
			log("$ wrote /etc/systemd/journald.conf.d/00-persistence.conf")
		}
	} else {
		log(styleGood("[DRY RUN] Would write: ") + "/etc/systemd/journald.conf.d/00-persistence.conf")
	}

	writeInstallMarker(cfg, log)
	return nil
}

// installMarker is written on every new install. It is not shipped in a
// package on purpose: a package would also land on systems installed before
// it existed. berserk's migrations use it to tell baseline installs (marker
// present) from older ones (no marker).
const installMarker = "/etc/berserkarch/install"

// writeInstallMarker records the ISO, the installer version, the edition and
// the install time in os-release style (KEY="value", shell-sourceable).
func writeInstallMarker(cfg *config.InstallConfig, log LineHandler) {
	iso := "unknown"
	if b, err := os.ReadFile("/version"); err == nil { // written by mkarchiso
		if v := strings.TrimSpace(string(b)); v != "" {
			iso = v
		}
	}
	content := fmt.Sprintf("ISO_VERSION=%q\nINSTALLER=\"falconia\"\nINSTALLER_VERSION=%q\nEDITION=%q\nINSTALL_DATE=%q\n",
		iso, config.Version, cfg.DesktopEnv, time.Now().UTC().Format(time.RFC3339))

	if cfg.DryRun {
		log(styleGood("[DRY RUN] Would write: ") + installMarker)
		for _, l := range strings.Split(strings.TrimSpace(content), "\n") {
			log("  " + l)
		}
		return
	}
	dst := "/mnt" + installMarker
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		log("Warning: create " + filepath.Dir(installMarker) + ": " + err.Error())
		return
	}
	if err := writeChroot(dst, content); err != nil {
		log("Warning: write install marker: " + err.Error())
		return
	}
	log("$ wrote " + installMarker)
}

// EnableServices enables and disables systemd units from data/services.go.
// Each enable is attempted unconditionally — if the unit doesn't exist
// because the package wasn't installed, it fails as a warning and moves on.
func EnableServices(cfg *config.InstallConfig, log LineHandler) error {
	for _, svc := range data.EnableFor(cfg.Hardware.IsVM()) {
		if err := RunChrootDry(cfg, log, "systemctl", "enable", svc); err != nil {
			log("Warning: could not enable " + svc + ": " + err.Error())
		}
	}

	for _, svc := range data.Disable {
		if err := RunChrootDry(cfg, log, "systemctl", "disable", svc); err != nil {
			log("Warning: could not disable " + svc + ": " + err.Error())
		}
	}

	return RunChrootDry(cfg, log, "systemctl", "set-default", "graphical.target")
}
