package installer

import (
	"os"
	"path/filepath"
	"testing"

	"falconia/config"
)

func TestKernelVersion(t *testing.T) {
	dir := t.TempDir()
	// Berserk's directory sorts first, which is what broke the old lookup.
	for kver, pkg := range map[string]string{
		"7.4.0-1-berserk": "berserk-kernel",
		"7.4.0-arch1-1":   "linux",
		"6.18.68-2-lts":   "linux-lts",
	} {
		if err := os.MkdirAll(filepath.Join(dir, kver), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, kver, "pkgbase"), []byte(pkg+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// Left behind by DKMS or an old kernel: no pkgbase.
	if err := os.MkdirAll(filepath.Join(dir, "1.0-old"), 0o755); err != nil {
		t.Fatal(err)
	}
	for pkg, want := range map[string]string{
		"berserk-kernel": "7.4.0-1-berserk", "linux": "7.4.0-arch1-1", "linux-lts": "6.18.68-2-lts",
	} {
		if got, err := kernelVersion(dir, pkg); err != nil || got != want {
			t.Errorf("%s: got %q, %v; want %q", pkg, got, err, want)
		}
	}
	if got, err := kernelVersion(dir, "linux-zen"); err == nil {
		t.Errorf("missing kernel: got %q, want an error", got)
	}
}

const lspci = `0000:00:02.0 VGA compatible controller [0300]: Intel Corporation UHD Graphics 620 [8086:3ea0]
0000:01:00.0 3D controller [0302]: NVIDIA Corporation GP108M [GeForce MX150] [10de:1d10] (rev a1)
0000:02:00.0 VGA compatible controller [0300]: NVIDIA Corporation TU116 [GeForce GTX 1660] [10de:2184] (rev a1)
0000:03:00.0 VGA compatible controller [0300]: NVIDIA Corporation GK208B [GeForce GT 710] [10de:128b] (rev a1)
0000:04:00.0 VGA compatible controller [0300]: Red Hat, Inc. Virtio 1.0 GPU [1af4:1050] (rev 01)
0000:05:00.0 Ethernet controller [0200]: Intel Corporation I219-V [8086:15be]
`

func TestParseGPUs(t *testing.T) {
	gpus := parseGPUs(lspci, func(addr string) bool { return addr == "0000:00:02.0" })
	want := []config.GPUInfo{
		{Vendor: "intel", HasDriver: true},
		{Vendor: "nvidia", NvidiaDriver: "580xx"},
		{Vendor: "nvidia", NvidiaDriver: "open"},
		{Vendor: "nvidia"},
		{Vendor: "virtual"},
	}
	if len(gpus) != len(want) {
		t.Fatalf("got %d GPUs, want %d: %+v", len(gpus), len(want), gpus)
	}
	for i, g := range gpus {
		if g.Model == "" {
			t.Errorf("GPU %d has no model", i)
		}
		g.Model = ""
		if g != want[i] {
			t.Errorf("GPU %d: got %+v, want %+v", i, g, want[i])
		}
	}
}

func TestRecommendDesktop(t *testing.T) {
	intel := config.GPUInfo{Vendor: "intel", HasDriver: true}
	noDriver := config.GPUInfo{Vendor: "amd"}
	virtual := config.GPUInfo{Vendor: "virtual", HasDriver: true}
	hw := func(vm string, gib float64, cores int, gpus ...config.GPUInfo) config.HardwareProfile {
		return config.HardwareProfile{VM: vm, RAMBytes: int64(gib * (1 << 30)), CPUCores: cores, GPUs: gpus}
	}
	cases := []struct {
		name string
		hw   config.HardwareProfile
		want string
	}{
		{"small VM", hw("kvm", 1.9, 4, virtual), "dwm"},
		{"two-core VM", hw("vmware", 7.7, 2, virtual), "dwm"},
		{"4 GB VM (3.8 reported)", hw("kvm", 3.8, 4, virtual), "i3"},
		{"big VM", hw("kvm", 31, 16, virtual), "i3"},
		{"VM without a GPU", hw("hyperv", 8, 4), "i3"},
		{"VM with GPU passthrough", hw("kvm", 15.5, 8, virtual, intel), "xfce"},
		{"metal 3 GB", hw("none", 3, 4, intel), "dwm"},
		{"metal 6 GB", hw("none", 6, 4, intel), "i3"},
		{"metal 8 GB", hw("none", 7.7, 8, intel), "xfce"},
		{"metal without a driver", hw("none", 32, 16, noDriver), "i3"},
		{"metal without a driver, two cores", hw("none", 8, 2, noDriver), "dwm"},
		{"metal, NVIDIA driver to be installed", hw("none", 16, 8, config.GPUInfo{Vendor: "nvidia", NvidiaDriver: "open"}), "xfce"},
	}
	for _, tc := range cases {
		if got, reason := RecommendDesktop(tc.hw); got != tc.want || reason == "" {
			t.Errorf("%s: got %s (%s), want %s", tc.name, got, reason, tc.want)
		}
	}
}

func TestSuggestSwapMiB(t *testing.T) {
	const gib = int64(1) << 30
	cases := []struct {
		ram, disk int64
		want      int
	}{
		{gib, 500 * gib, 2048},
		{4 * gib * 95 / 100, 500 * gib, 4096}, // reported a bit under 4 GiB
		{64 * gib, 500 * gib, 8192},
		{16 * gib, 40 * gib, 4096},
		{16 * gib, 8 * gib, 1024},
		{0, 0, 4096},
	}
	for _, tc := range cases {
		if got := SuggestSwapMiB(tc.ram, tc.disk); got != tc.want {
			t.Errorf("SuggestSwapMiB(%d, %d) = %d, want %d", tc.ram, tc.disk, got, tc.want)
		}
	}
}
