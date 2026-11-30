package rdma

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

func TestResolveStatsNetDev(t *testing.T) {
	for _, tc := range []struct {
		name      string
		logical   string
		port      int
		members   string
		ports     map[string]string
		want      string
		wantError bool
	}{
		{"bond member", "bond0", 1, "eth1 eth2", map[string]string{"eth1": "0"}, "eth1", false},
		{"second PF port", "", 2, "", map[string]string{"eth1": "0", "eth2": "1"}, "eth2", false},
		{"ambiguous", "bond0", 1, "eth1 eth2", map[string]string{"eth1": "", "eth2": ""}, "", true},
		{"missing", "", 1, "", nil, "", true},
		{"wrong single port", "bond0", 2, "eth1", map[string]string{"eth1": "0"}, "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			write := func(name, value string) {
				t.Helper()
				p := filepath.Join(root, name)
				if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, []byte(value), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if tc.members != "" {
				write("class/net/bond0/bonding/slaves", tc.members)
			}
			for n, port := range tc.ports {
				write("class/net/"+n+"/dev_port", port)
				write("class/net/"+n+"/phys_port_name", "p"+port)
				pci := filepath.Join(root, "bus/pci/devices/0000:01:00.0")
				if err := os.MkdirAll(filepath.Join(pci, "net", n), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(pci, filepath.Join(root, "class/net", n, "device")); err != nil {
					t.Fatal(err)
				}
			}
			write("class/infiniband/mlx5_0/ports/"+strconv.Itoa(tc.port)+"/link_layer", "Ethernet")
			if tc.logical != "" {
				write("class/infiniband/mlx5_0/ports/"+strconv.Itoa(tc.port)+"/gid_attrs/ndevs/0", tc.logical)
			}
			if err := os.MkdirAll(filepath.Join(root, "bus/pci/devices/0000:01:00.0"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(filepath.Join(root, "bus/pci/devices/0000:01:00.0"), filepath.Join(root, "class/infiniband/mlx5_0/device")); err != nil {
				t.Fatal(err)
			}
			attr, ae := NewSysfsProvider().readPortAttributes(root, "mlx5_0", tc.port)
			if ae != nil || attr.NetDev != tc.logical || attr.StatsNetDev == nil || *attr.StatsNetDev != tc.want || (attr.StatsNetDevError != "") != tc.wantError {
				t.Fatalf("attributes: %+v, error %v", attr, ae)
			}
			got, err := resolveStatsNetDev(root, "0000:01:00.0", tc.port, 2, tc.logical)
			if got != tc.want || (err != nil) != tc.wantError {
				t.Fatalf("got (%q, %v), want (%q, error=%v)", got, err, tc.want, tc.wantError)
			}
		})
	}
}

func TestPortStatisticsSource_Attributes(t *testing.T) {
	for _, tc := range []struct {
		name            string
		gids            []string
		devPorts        map[string]string
		physicalNames   map[string]string
		vf              string
		port, portCount int
		want            string
	}{
		{name: "single function physical port one", gids: []string{"bond0"}, devPorts: map[string]string{"eth1": "1"}, physicalNames: map[string]string{"eth1": "p1"}, port: 1, portCount: 1, want: "eth1"},
		{name: "physical name only", devPorts: map[string]string{}, physicalNames: map[string]string{"eth1": "p0", "eth2": "p1"}, port: 2, portCount: 2, want: "eth2"},
		{name: "conflicting attributes", physicalNames: map[string]string{"eth1": "p1"}, devPorts: map[string]string{"eth1": "0"}, port: 2, portCount: 2},
		{name: "VLAN fallback", gids: []string{"vlan10"}, devPorts: map[string]string{"eth1": "0"}, physicalNames: map[string]string{"eth1": "p0"}, port: 1, portCount: 1, want: "eth1"},
		{name: "multiple GIDs same source", gids: []string{"vlan10", "eth1"}, devPorts: map[string]string{"eth1": "0"}, physicalNames: map[string]string{"eth1": "p0"}, port: 1, portCount: 1, want: "eth1"},
		{name: "multiple GIDs ambiguous", gids: []string{"eth1", "eth2"}, devPorts: map[string]string{"eth1": "0", "eth2": "1"}, physicalNames: map[string]string{"eth1": "p0", "eth2": "p1"}, port: 1, portCount: 2},
		{name: "representor excluded", gids: []string{"rep0"}, devPorts: map[string]string{"rep0": "0"}, physicalNames: map[string]string{"rep0": "pf0vf1"}, port: 1, portCount: 1},
		{name: "VF excluded from fallback", devPorts: map[string]string{"eth1": "0"}, physicalNames: map[string]string{"eth1": "p0"}, vf: "eth1", port: 1, portCount: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			write := func(path, value string) {
				t.Helper()
				p := filepath.Join(root, path)
				if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, []byte(value), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			pci := filepath.Join(root, "bus/pci/devices/0000:01:00.0")
			if err := os.MkdirAll(pci, 0o755); err != nil {
				t.Fatal(err)
			}
			for i := 1; i <= tc.portCount; i++ {
				write("class/infiniband/mlx5_0/ports/"+strconv.Itoa(i)+"/link_layer", "Ethernet")
			}
			if err := os.Symlink(pci, filepath.Join(root, "class/infiniband/mlx5_0/device")); err != nil {
				t.Fatal(err)
			}
			for name, physical := range tc.physicalNames {
				write("class/net/"+name+"/phys_port_name", physical)
				if v, ok := tc.devPorts[name]; ok {
					write("class/net/"+name+"/dev_port", v)
				}
				if err := os.MkdirAll(filepath.Join(pci, "net", name), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(pci, filepath.Join(root, "class/net", name, "device")); err != nil {
					t.Fatal(err)
				}
			}
			if tc.vf != "" {
				write("bus/pci/devices/0000:01:00.0/physfn", "parent")
			}
			for i, name := range tc.gids {
				write("class/infiniband/mlx5_0/ports/"+strconv.Itoa(tc.port)+"/gid_attrs/ndevs/"+strconv.Itoa(i), name)
			}
			if len(tc.gids) > 0 && tc.gids[0] == "bond0" {
				write("class/net/bond0/bonding/slaves", "eth1")
			}
			attr, err := NewSysfsProvider().readPortAttributes(root, "mlx5_0", tc.port)
			if err != nil || attr.StatsNetDev == nil || *attr.StatsNetDev != tc.want || (attr.StatsNetDevError != "") != (tc.want == "") {
				t.Fatalf("got %+v, %v; want %q", attr, err, tc.want)
			}
		})
	}
}
