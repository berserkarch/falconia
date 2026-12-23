// Command pkgsets prints the package sets falconia can install, for the
// install-check workflow. It reads falconia's own data package, so there is no
// second copy of the lists. It is not part of the installer.
//
//	pkgsets sets              every set: "<name>\t<packages>"
//	pkgsets names             every package falconia names, once each
//	pkgsets stages <edition>  one install, a line per pacman call, in order
//
// How the lists are combined follows installer/base.go, postinstall.go,
// drivers.go and bootloader.go: change it here when it changes there.
//
// $TEST_PACKAGE is added to the xfce edition, to check that failures show up.
package main

import (
	"fmt"
	"os"
	"sort"
	"strings"

	"falconia/config"
	"falconia/data"
)

type set struct {
	name string
	pkgs []string
}

// base is what pacstrap and the bootloader step install.
func base(kernel, fs, cpu string) []string {
	l := data.New().Add(data.Base...)
	for _, k := range (&config.InstallConfig{Kernel: kernel}).Kernels() {
		l.Add(k, k+"-headers")
	}
	return l.AddMap(data.ByFilesystem, fs).
		Add(data.Encryption...).
		AddMap(data.ByMicrocode, cpu).
		Build()
}

var bootloader = []string{"grub", "efibootmgr"}

func desktop(edition string) []string {
	if edition == "none" {
		return nil
	}
	l := data.New().Add(data.CommonDE...).AddMap(data.ByDE, edition)
	if p := os.Getenv("TEST_PACKAGE"); p != "" && edition == "xfce" {
		l.Add(p)
	}
	return l.Build()
}

func join(lists ...[]string) []string {
	l := data.New()
	for _, pkgs := range lists {
		l.Add(pkgs...)
	}
	return l.Build()
}

func keys(m map[string][]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func extras() []string {
	l := data.New()
	for _, c := range data.ExtraCategories {
		for _, e := range c.Entries {
			if !e.IsHeader {
				l.Add(e.Name)
			}
		}
	}
	return l.Build()
}

func editions() []string { return append([]string{"none"}, keys(data.ByDE)...) }

func sets() []set {
	const kernel, fs = "berserk-kernel", "ext4"
	std := join(base(kernel, fs, "intel"), bootloader)

	var out []set
	add := func(name string, lists ...[]string) { out = append(out, set{name, join(lists...)}) }

	for _, k := range []string{"linux", "linux-lts", "linux-zen", "linux-hardened"} {
		add("kernel "+k, base(k, fs, "intel"), bootloader)
	}
	for _, f := range keys(data.ByFilesystem) {
		add("filesystem "+f, base(kernel, f, "intel"), bootloader)
	}
	for _, c := range keys(data.ByMicrocode) {
		add("microcode "+c, base(kernel, fs, c), bootloader)
	}
	for _, ed := range editions() {
		de := desktop(ed)
		add(ed, std, de)
		for _, v := range keys(data.ByVM) {
			add(ed+" + VM "+v, std, de, data.ByVM[v])
		}
		for _, d := range keys(data.ByDriver) {
			b := std
			if d == "nvidia-open" { // only picked for the stock kernel
				b = join(base("linux", fs, "intel"), bootloader)
			}
			add(ed+" + driver "+d, b, de, data.ByDriver[d])
			if strings.HasPrefix(d, "nvidia") {
				add(ed+" + driver "+d+" hybrid", b, de, data.ByDriver[d], []string{"nvidia-prime"})
			}
		}
		for _, e := range extras() {
			add(ed+" + extra "+e, std, de, []string{e})
		}
	}
	return out
}

func main() {
	args := os.Args[1:]
	switch {
	case len(args) == 1 && args[0] == "sets":
		for _, s := range sets() {
			fmt.Println(s.name + "\t" + strings.Join(s.pkgs, " "))
		}
	case len(args) == 1 && args[0] == "names":
		l := data.New()
		for _, s := range sets() {
			l.Add(s.pkgs...)
		}
		names := l.Build()
		sort.Strings(names)
		fmt.Println(strings.Join(names, "\n"))
	case len(args) == 2 && args[0] == "stages":
		if _, ok := data.ByDE[args[1]]; !ok {
			fmt.Fprintln(os.Stderr, "unknown edition: "+args[1])
			os.Exit(2)
		}
		fmt.Println(strings.Join(base("berserk-kernel", "ext4", "intel"), " "))
		fmt.Println(strings.Join(bootloader, " "))
		fmt.Println(strings.Join(desktop(args[1]), " "))
	default:
		fmt.Fprintln(os.Stderr, "usage: pkgsets sets | names | stages <edition>")
		os.Exit(2)
	}
}
