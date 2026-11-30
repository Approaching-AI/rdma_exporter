package rdma

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

var representorPortName = regexp.MustCompile(`^(c[0-9]+)?pf[0-9]+(hpf|(vf|sf)[0-9]+)$`)

// IsRepresentorPhysPortName identifies mlx5 representor ports.
func IsRepresentorPhysPortName(name string) bool { return representorPortName.MatchString(name) }

// resolveStatsNetDev keeps logical port metadata separate from ethtool's physical source.
func resolveStatsNetDev(root, pci string, port, portCount int, logical string) (string, error) {
	read := func(name, attr string) string {
		b, _ := os.ReadFile(filepath.Join(root, "class/net", name, attr))
		return strings.TrimSpace(string(b))
	}
	physical := func(name string) bool {
		if IsRepresentorPhysPortName(read(name, "phys_port_name")) {
			return false
		}
		_, err := os.Lstat(filepath.Join(root, "class/net", name, "device/physfn"))
		return os.IsNotExist(err)
	}
	members, bondErr := os.ReadFile(filepath.Join(root, "class/net", logical, "bonding/slaves"))
	if logical != "" && os.IsNotExist(bondErr) {
		if IsRepresentorPhysPortName(read(logical, "phys_port_name")) {
			return "", fmt.Errorf("netdev %s is a representor", logical)
		}
		path, err := filepath.EvalSymlinks(filepath.Join(root, "class/net", logical, "device"))
		if err == nil && physical(logical) && (!pciFunctionBDFPattern.MatchString(pci) || filepath.Base(path) == pci) {
			return logical, nil // The GID table supplies the port-level association.
		}
		if !pciFunctionBDFPattern.MatchString(pci) {
			return logical, nil
		}
		logical = "" // A VLAN or other logical GID interface needs a physical source.
	}
	if logical != "" && bondErr != nil {
		return "", fmt.Errorf("read bond %s members: %w", logical, bondErr)
	}
	if !pciFunctionBDFPattern.MatchString(pci) {
		return "", fmt.Errorf("no PCI identity for port %d", port)
	}
	names := strings.Fields(string(members))
	if logical == "" {
		entries, err := os.ReadDir(filepath.Join(root, busPCIDevicesDir, pci, "net"))
		if err != nil {
			return "", fmt.Errorf("read PCI netdevs: %w", err)
		}
		for _, e := range entries {
			names = append(names, e.Name())
		}
	}
	var candidates []string
	seen := make(map[string]bool)
	for _, name := range names {
		if seen[name] || !physical(name) {
			continue
		}
		seen[name] = true
		path, err := filepath.EvalSymlinks(filepath.Join(root, "class/net", name, "device"))
		if err == nil && filepath.Base(path) == pci {
			candidates = append(candidates, name)
		}
	}
	// A single-port RDMA function can have a nonzero physical card port.
	if portCount == 1 && port == 1 && len(candidates) == 1 {
		return candidates[0], nil
	}
	// For multiport functions, use the physical port index to disambiguate.
	var matched []string
	for _, name := range candidates {
		n, err := strconv.Atoi(read(name, "dev_port"))
		physicalPort := read(name, "phys_port_name")
		if strings.HasPrefix(physicalPort, "p") {
			if pn, pe := strconv.Atoi(strings.TrimPrefix(physicalPort, "p")); pe == nil {
				if err == nil && n != pn {
					continue
				}
				n, err = pn, nil
			}
		}
		if err == nil && n == port-1 {
			matched = append(matched, name)
		}
	}
	if len(matched) == 1 {
		return matched[0], nil
	}
	return "", fmt.Errorf("cannot uniquely map PCI %s port %d to physical netdev (%d candidates)", pci, port, len(candidates))
}
