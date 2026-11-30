package rdma

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
)

func TestPortStatisticsSources(t *testing.T) {
	var cases []struct {
		Name, PCI   string
		Port        int
		PortCount   int `json:"port_count"`
		GIDs        []string
		Bonds       map[string]string
		Lower       map[string][]string
		Directories []string
		Links       map[string]string
		Interfaces  []struct {
			Name, PCI string
			DevPort   *string `json:"dev_port"`
			PhysPort  string  `json:"phys_port"`
			VF        bool
		}
		Want  []string
		Error bool
	}
	data, err := os.ReadFile("testdata/sysfs/netdev_sources/cases.json")
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(data, &cases); err != nil {
		t.Fatal(err)
	}
	for _, tc := range cases {
		t.Run(tc.Name, func(t *testing.T) {
			root := t.TempDir()
			mkdir := func(path string) {
				t.Helper()
				if err := os.MkdirAll(filepath.Join(root, path), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			write := func(path, value string) {
				t.Helper()
				mkdir(filepath.Dir(path))
				if err := os.WriteFile(filepath.Join(root, path), []byte(value), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			link := func(path, target string) {
				t.Helper()
				mkdir(filepath.Dir(path))
				if err := os.Symlink(target, filepath.Join(root, path)); err != nil {
					t.Fatal(err)
				}
			}
			for _, dir := range tc.Directories {
				mkdir(dir)
			}
			for path, target := range tc.Links {
				link(path, target)
			}
			for i := 1; i <= tc.PortCount; i++ {
				write("class/infiniband/mlx5_0/ports/"+strconv.Itoa(i)+"/link_layer", "Ethernet")
			}
			link("class/infiniband/mlx5_0/device", "../../../bus/pci/devices/"+tc.PCI)
			for _, iface := range tc.Interfaces {
				mkdir("bus/pci/devices/" + iface.PCI + "/net/" + iface.Name)
				write("class/net/"+iface.Name+"/phys_port_name", iface.PhysPort)
				if iface.DevPort != nil {
					write("class/net/"+iface.Name+"/dev_port", *iface.DevPort)
				}
				link("class/net/"+iface.Name+"/device", "../../../bus/pci/devices/"+iface.PCI)
				if iface.VF {
					link("bus/pci/devices/"+iface.PCI+"/physfn", "../0000:00:00.0")
				}
			}
			for i, gid := range tc.GIDs {
				write("class/infiniband/mlx5_0/ports/"+strconv.Itoa(tc.Port)+"/gid_attrs/ndevs/"+strconv.Itoa(i), gid)
			}
			for name, lowers := range tc.Lower {
				for _, lower := range lowers {
					link("class/net/"+name+"/lower_"+lower, "../"+lower)
				}
			}
			for name, members := range tc.Bonds {
				write("class/net/"+name+"/bonding/slaves", members)
			}
			attr, err := NewSysfsProvider().readPortAttributes(root, "mlx5_0", tc.Port)
			if err != nil {
				t.Fatal(err)
			}
			var names []string
			for _, source := range attr.StatsNetDevs {
				names = append(names, source.Name)
			}
			if !slices.Equal(names, tc.Want) || (attr.StatsNetDevError != "") != tc.Error {
				t.Fatalf("sources=%v error=%q, want %v error=%v", names, attr.StatsNetDevError, tc.Want, tc.Error)
			}
			if len(tc.GIDs) > 0 && attr.NetDev != tc.GIDs[0] {
				t.Fatal("logical port metadata changed")
			}
		})
	}
}
