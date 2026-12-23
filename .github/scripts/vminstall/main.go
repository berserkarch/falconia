// Command vminstall runs falconia's real install steps without the TUI, for the
// VM check (vm-check.py). It ERASES the given disk without asking, so it only
// runs in a virtual machine and is not part of falconia.
package main

import (
	"flag"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"falconia/config"
	"falconia/data"
	"falconia/installer"
	"falconia/tui/steps"
)

func main() {
	cfg := config.Defaults()
	cfg.NetworkMode = "ethernet"
	cfg.Timezone = "Asia/Kolkata"
	cfg.Hardware = installer.DetectHardware()
	cfg.Firmware = installer.DetectFirmware()

	flag.StringVar(&cfg.Disk, "disk", "", "disk to erase and install to")
	flag.StringVar(&cfg.DesktopEnv, "desktop", "", "edition")
	flag.StringVar(&cfg.Bootloader, "bootloader", cfg.Bootloader, "grub | systemd-boot")
	flag.StringVar(&cfg.Filesystem, "fs", cfg.Filesystem, "ext4 | btrfs | xfs")
	flag.StringVar(&cfg.SwapMode, "swap", cfg.SwapMode, "none | partition | file")
	flag.IntVar(&cfg.SwapSize, "swap-size", 2048, "MiB")
	flag.StringVar(&cfg.EncryptionPass, "luks", "", "encrypt the root partition with this passphrase")
	password := flag.String("password", "", "password of root and the user")
	flag.BoolVar(&cfg.DryRun, "dry-run", false, "only print what would be done")
	flag.Parse()

	if !cfg.Hardware.IsVM() && !cfg.DryRun {
		fatal("not a virtual machine, refusing to touch a disk")
	}
	if cfg.Disk == "" || cfg.DesktopEnv == "" || *password == "" {
		fatal("-disk, -desktop and -password are required")
	}
	cfg.EncryptDisk = cfg.EncryptionPass != ""
	cfg.RootPassword = *password
	cfg.Users = []config.User{{
		Username: "tester",
		Password: *password,
		Shell:    "/bin/zsh",
		Groups:   append([]string{"wheel"}, data.DefaultUserGroups...),
	}}

	fmt.Printf("firmware=%s vm=%s cpu=%s\n", cfg.Firmware, cfg.Hardware.VM, cfg.Hardware.CPU)
	state := installer.NewState(cfg)
	if !cfg.DryRun {
		// falconia pings 1.1.1.1, and GitHub's runners drop ICMP. Check over
		// HTTPS and skip only that step.
		client := http.Client{Timeout: 20 * time.Second}
		resp, err := client.Get("https://packages.berserkarch.org/berserkarch-core/x86_64/berserkarch-core.db")
		if err != nil {
			fatal("no internet connection: " + err.Error())
		}
		resp.Body.Close()
		state.MarkDone(data.StepVerifyInternet)
	}
	step, err := steps.RunInstall(state, func(l string) { fmt.Println(l) })
	if err != nil {
		fatal(strings.ReplaceAll(fmt.Sprintf("step %q: %v", step, err), "\n", " "))
	}
	fmt.Println("VMINSTALL-OK")
}

func fatal(msg string) {
	fmt.Println("VMINSTALL-FAILED " + msg)
	os.Exit(1)
}
