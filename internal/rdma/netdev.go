package rdma

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
)

var errNonPhysicalNetDev = errors.New("netdev is not a physical port")

var representorPortName = regexp.MustCompile(`^(c[0-9]+)?pf[0-9]+(hpf|(vf|sf)[0-9]+)$`)

// IsRepresentorPhysPortName identifies mlx5 representor ports.
func IsRepresentorPhysPortName(name string) bool { return representorPortName.MatchString(name) }

// resolveStatsNetDev keeps logical port metadata separate from ethtool's physical source.
func resolveStatsNetDev(root, pci string, port, portCount int, logical string) (string, error) {
	read := func(name, attr string) string {
		b, _ := os.ReadFile(filepath.Join(root, "class/net", name, attr))
		return strings.TrimSpace(string(b))
	}
	members, bondErr := os.ReadFile(filepath.Join(root, "class/net", logical, "bonding/slaves"))
	if logical != "" && os.IsNotExist(bondErr) {
		physicalPCI, err := physicalNetDevPCI(root, logical)
		if errors.Is(err, errNonPhysicalNetDev) {
			return "", err
		}
		if err == nil && (!pciFunctionBDFPattern.MatchString(pci) || physicalPCI == pci) {
			return logical, nil
		} // The GID table supplies the port association.
		_, netErr := os.Stat(filepath.Join(root, "class/net"))
		if os.IsNotExist(err) && os.IsNotExist(netErr) {
			return logical, nil
		} // Preserve partial/chroot sysfs roots.
		if !pciFunctionBDFPattern.MatchString(pci) {
			return "", fmt.Errorf("cannot validate netdev %s", logical)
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
		if seen[name] {
			continue
		}
		seen[name] = true
		physicalPCI, err := physicalNetDevPCI(root, name)
		if err == nil && physicalPCI == pci {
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

// resolvePortStatsNetDevs expands a single logical bond port, retaining every
// physical member. Multiport fallback still requires port-level disambiguation.
func resolvePortStatsNetDevs(root, pci string, port, count int, logicals []string) ([]NetDevSource, error) {
	if len(logicals) == 0 {
		logicals = []string{""}
	}
	sources := make(map[string]NetDevSource)
	var errs []error
	var groups [][]string
	var bondSources []string
	for _, logical := range logicals {
		base, e := baseNetDev(root, logical)
		if e != nil {
			errs = append(errs, e)
			continue
		}
		logical = base
		members, err := os.ReadFile(filepath.Join(root, "class/net", logical, "bonding/slaves"))
		var names []string
		isBond := err == nil && count == 1 && port == 1
		if isBond {
			for _, name := range strings.Fields(string(members)) {
				memberPCI, e := physicalNetDevPCI(root, name)
				if errors.Is(e, errNonPhysicalNetDev) {
					continue
				}
				if e != nil {
					errs = append(errs, fmt.Errorf("resolve bond member %s: %w", name, e))
					continue
				}
				if !pciFunctionBDFPattern.MatchString(memberPCI) {
					errs = append(errs, fmt.Errorf("no PCI identity for member %s", name))
					continue
				}
				names = append(names, name)
				sources[name] = NetDevSource{Name: name, PCIAddr: memberPCI}
			}
			if len(names) == 0 {
				errs = append(errs, fmt.Errorf("no physical members for bond %s", logical))
			}
		} else {
			name, e := resolveStatsNetDev(root, pci, port, count, logical)
			if e != nil {
				errs = append(errs, e)
				continue
			}
			names = []string{name}
			sourcePCI := pci
			if path, e := filepath.EvalSymlinks(filepath.Join(root, "class/net", name, "device")); e == nil && pciFunctionBDFPattern.MatchString(filepath.Base(path)) {
				sourcePCI = filepath.Base(path)
			}
			sources[name] = NetDevSource{Name: name, PCIAddr: sourcePCI}
		}
		if len(names) == 0 {
			continue
		}
		slices.Sort(names)
		groups = append(groups, names)
		if isBond && len(names) > len(bondSources) {
			bondSources = names
		}
	}
	// Compare after all GIDs have been resolved: a bond authority can appear
	// after its individual member GIDs in the kernel table.
	if len(groups) > 0 {
		expected := bondSources
		if expected == nil {
			expected = groups[0]
		}
		for _, group := range groups {
			compatible := slices.Equal(expected, group)
			if bondSources != nil {
				compatible = true
				for _, name := range group {
					if !slices.Contains(expected, name) {
						compatible = false
						break
					}
				}
			}
			if !compatible {
				return []NetDevSource{}, errors.Join(append(errs, fmt.Errorf("conflicting physical sources across GID interfaces"))...)
			}
		}
	}

	result := make([]NetDevSource, 0, len(sources))
	for _, source := range sources {
		result = append(result, source)
	}
	slices.SortFunc(result, func(a, b NetDevSource) int { return strings.Compare(a.Name, b.Name) })
	return result, errors.Join(errs...)
}

// VLANs expose their lower device through sysfs links. Stop at hardware or a
// bond; multiple unrelated lowers are not a unique RDMA mapping.
func baseNetDev(root, name string) (string, error) {
	seen := make(map[string]bool)
	for name != "" {
		if seen[name] {
			return "", fmt.Errorf("cyclic lower netdev relationship at %s", name)
		}
		seen[name] = true
		path := filepath.Join(root, "class/net", name)
		if _, err := os.Stat(filepath.Join(path, "bonding/slaves")); err == nil {
			return name, nil
		}
		if _, err := os.Stat(filepath.Join(path, "device")); err == nil {
			return name, nil
		}
		entries, err := os.ReadDir(path)
		if os.IsNotExist(err) {
			return name, nil
		}
		if err != nil {
			return "", fmt.Errorf("read netdev %s: %w", name, err)
		}
		lower := ""
		for _, entry := range entries {
			if strings.HasPrefix(entry.Name(), "lower_") && entry.Type()&os.ModeSymlink != 0 {
				candidate := strings.TrimPrefix(entry.Name(), "lower_")
				if lower != "" && lower != candidate {
					return "", fmt.Errorf("multiple lower devices for %s", name)
				}
				lower = candidate
			}
		}
		if lower == "" {
			return name, nil
		}
		name = lower
	}
	return name, nil
}

// Share physical eligibility checks between direct, PCI and bond resolution.
func physicalNetDevPCI(root, name string) (string, error) {
	path := filepath.Join(root, "class/net", name)
	physicalName, err := os.ReadFile(filepath.Join(path, "phys_port_name"))
	if err != nil && !os.IsNotExist(err) && !errors.Is(err, syscall.EOPNOTSUPP) {
		return "", err
	}
	if IsRepresentorPhysPortName(strings.TrimSpace(string(physicalName))) {
		return "", fmt.Errorf("%s is a representor: %w", name, errNonPhysicalNetDev)
	}
	if _, err := os.Lstat(filepath.Join(path, "device/physfn")); err == nil {
		return "", fmt.Errorf("%s is a VF: %w", name, errNonPhysicalNetDev)
	} else if !os.IsNotExist(err) {
		return "", err
	}
	device, err := filepath.EvalSymlinks(filepath.Join(path, "device"))
	if err != nil {
		return "", err
	}
	return filepath.Base(device), nil
}
