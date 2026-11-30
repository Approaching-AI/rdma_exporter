package collector

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/yuuki/rdma_exporter/internal/rdma"
)

var (
	netdevPrioStatPattern        = regexp.MustCompile(`^rx_prio([0-7])_(buf_discard|cong_discard|discards|marked)$`)
	pciStallPercentPattern       = regexp.MustCompile(`^outbound_pci_stalled_(rd|wr)$`)
	pciStallSecondsPattern       = regexp.MustCompile(`^outbound_pci_stalled_(rd|wr)_events$`)
	pciSignalPattern             = regexp.MustCompile(`^(rx|tx)_pci_signal_integrity$`)
	phyLanePattern               = regexp.MustCompile(`^rx_err_lane_([0-9]+)_phy$`)
	globalPauseFramesPattern     = regexp.MustCompile(`^(rx|tx)_global_pause$`)
	globalPauseDurationPattern   = regexp.MustCompile(`^(rx|tx)_global_pause_duration$`)
	globalPauseTransitionPattern = regexp.MustCompile(`^rx_global_pause_transition$`)
	pauseStormEventsPattern      = regexp.MustCompile(`^tx_pause_storm_(warning|error)_events$`)
	vportRDMAPattern             = regexp.MustCompile(`^(rx|tx)_vport_rdma_(unicast|multicast)_(bytes|packets)$`)
	pciFunctionBDFPattern        = regexp.MustCompile(`(?i)^[0-9a-f]{4}:[0-9a-f]{2}:[0-9a-f]{2}\.[0-9a-f]$`)
)

func (c *RdmaCollector) emitNetDevHWMetrics(
	ch chan<- prometheus.Metric,
	deviceName, portID, netDev, pciAddr string,
	stats map[string]uint64,
	skipVPort bool,
) {
	for _, name := range sortedKeys(stats) {
		if owner := c.pcieOwners[pcieCounter{pciAddr, name}]; owner != "" && owner != netDev {
			continue
		}
		value := float64(stats[name])
		if matches := netdevPrioStatPattern.FindStringSubmatch(name); matches != nil {
			desc := c.netdevPrioDesc(matches[2])
			if desc == nil {
				continue
			}
			ch <- prometheus.MustNewConstMetric(desc, prometheus.CounterValue, value, deviceName, portID, netDev, matches[1])
			continue
		}
		if matches := pciStallPercentPattern.FindStringSubmatch(name); matches != nil {
			ch <- prometheus.MustNewConstMetric(
				c.pcieOutboundStalledPercentDesc,
				prometheus.GaugeValue,
				value,
				deviceName, portID, netDev, matches[1],
			)
			continue
		}
		if matches := pciStallSecondsPattern.FindStringSubmatch(name); matches != nil {
			ch <- prometheus.MustNewConstMetric(
				c.pcieOutboundStalledSecondsDesc,
				prometheus.CounterValue,
				value,
				deviceName, portID, netDev, matches[1],
			)
			continue
		}
		if matches := pciSignalPattern.FindStringSubmatch(name); matches != nil {
			ch <- prometheus.MustNewConstMetric(
				c.pcieSignalIntegrityDesc,
				prometheus.CounterValue,
				value,
				deviceName, portID, netDev, matches[1],
			)
			continue
		}
		if matches := phyLanePattern.FindStringSubmatch(name); matches != nil {
			ch <- prometheus.MustNewConstMetric(
				c.phyRxErrLaneDesc,
				prometheus.CounterValue,
				value,
				deviceName, portID, netDev, matches[1],
			)
			continue
		}
		if matches := globalPauseFramesPattern.FindStringSubmatch(name); matches != nil {
			ch <- prometheus.MustNewConstMetric(
				c.netdevGlobalPauseFramesDesc,
				prometheus.CounterValue,
				value,
				deviceName, portID, netDev, matches[1],
			)
			continue
		}
		if matches := globalPauseDurationPattern.FindStringSubmatch(name); matches != nil {
			ch <- prometheus.MustNewConstMetric(
				c.netdevGlobalPauseDurationDesc,
				prometheus.CounterValue,
				value,
				deviceName, portID, netDev, matches[1],
			)
			continue
		}
		if globalPauseTransitionPattern.MatchString(name) {
			ch <- prometheus.MustNewConstMetric(
				c.netdevGlobalPauseTransitionsDesc,
				prometheus.CounterValue,
				value,
				deviceName, portID, netDev,
			)
			continue
		}
		if matches := pauseStormEventsPattern.FindStringSubmatch(name); matches != nil {
			ch <- prometheus.MustNewConstMetric(
				c.netdevPauseStormEventsDesc,
				prometheus.CounterValue,
				value,
				deviceName, portID, netDev, matches[1],
			)
			continue
		}
		if matches := vportRDMAPattern.FindStringSubmatch(name); matches != nil {
			if skipVPort {
				continue
			}
			desc := c.netdevVPortRDMABytesDesc
			if matches[3] == "packets" {
				desc = c.netdevVPortRDMAPacketsDesc
			}
			ch <- prometheus.MustNewConstMetric(
				desc,
				prometheus.CounterValue,
				value,
				deviceName, portID, netDev, matches[1], matches[2],
			)
			continue
		}

		desc, ok := c.netDevPlainCounterDesc(name)
		if !ok {
			continue
		}
		ch <- prometheus.MustNewConstMetric(desc, prometheus.CounterValue, value, deviceName, portID, netDev)
	}
}

func (c *RdmaCollector) netdevPrioDesc(kind string) *prometheus.Desc {
	switch kind {
	case "buf_discard":
		return c.netdevPrioBufDiscardDesc
	case "cong_discard":
		return c.netdevPrioCongDiscardDesc
	case "discards":
		return c.netdevPrioDiscardsDesc
	case "marked":
		return c.netdevPrioECNMarkedDesc
	default:
		return nil
	}
}

func (c *RdmaCollector) netDevPlainCounterDesc(name string) (*prometheus.Desc, bool) {
	switch name {
	case "dev_out_of_buffer":
		return c.netdevDevOutOfBufferDesc, true
	case "rx_out_of_buffer":
		return c.netdevRxOutOfBufferDesc, true
	case "rx_discards_phy":
		return c.netdevRxDiscardsPhyDesc, true
	case "outbound_pci_buffer_overflow":
		return c.pcieOutboundOverflowDesc, true
	case "rx_corrected_bits_phy":
		return c.phyRxCorrectedBitsDesc, true
	case "rx_pcs_symbol_err_phy":
		return c.phyRxPCSSymbolErrDesc, true
	case "rx_bits_phy":
		return c.phyRxBitsDesc, true
	case "rx_crc_errors_phy":
		return c.phyRxCRCErrorsDesc, true
	case "link_down_events_phy":
		return c.phyLinkDownEventsDesc, true
	default:
		return nil, false
	}
}

func ethernetNetDevOwners(devices []rdma.Device) map[string]int {
	owners := make(map[string]int)
	for _, device := range devices {
		if device.IsVF {
			continue
		}
		for _, port := range device.Ports {
			if port.Attributes.LinkLayer != "Ethernet" || port.Attributes.NetDev == "" {
				continue
			}
			owners[port.Attributes.NetDev]++
		}
	}
	return owners
}

func isPCIFunctionBDF(pciAddr string) bool {
	return pciFunctionBDFPattern.MatchString(pciAddr)
}

func isRepresentorPhysPortName(name string) bool {
	return rdma.IsRepresentorPhysPortName(name)
}

func statsNetDevs(attr rdma.PortAttributes, pci string) []rdma.NetDevSource {
	if attr.StatsNetDevs != nil {
		return attr.StatsNetDevs
	}
	if attr.NetDev == "" {
		return nil
	}
	return []rdma.NetDevSource{{Name: attr.NetDev, PCIAddr: pci}}
}

func (c *RdmaCollector) lookupPhysPortName(netdev string) string {
	if c.physPortName != nil {
		return c.physPortName(netdev)
	}
	return readNetDevPhysPortName(netdev)
}

func readNetDevPhysPortName(netdev string) string {
	return readNetDevPhysPortNameFrom("/sys", netdev)
}

func readNetDevPhysPortNameFrom(root, netdev string) string {
	if netdev == "" || strings.ContainsAny(netdev, `/\:`) || strings.Contains(netdev, "..") {
		return ""
	}
	data, err := os.ReadFile(filepath.Join(root, "class", "net", netdev, "phys_port_name"))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

func isPCIeStat(name string) bool {
	return pciStallPercentPattern.MatchString(name) || pciStallSecondsPattern.MatchString(name) || pciSignalPattern.MatchString(name) || name == "outbound_pci_buffer_overflow"
}

type pcieCounter struct{ pci, stat string }

// Remember ownership per available field, so a missing field on one interface
// does not hide a supported counter on another. Read failures never move it.
func (c *RdmaCollector) preparePCIeOwners(ctx context.Context, devices []rdma.Device, cache map[string]netDevStatsCacheEntry, owners map[string]netDevPortOwner) {
	sources := make(map[string]rdma.NetDevSource)
	for _, device := range devices {
		if device.IsVF {
			continue
		}
		for _, port := range device.Ports {
			if port.Attributes.LinkLayer != "Ethernet" {
				continue
			}
			for _, source := range statsNetDevs(port.Attributes, device.PCIAddr) {
				if port.Attributes.StatsNetDevs != nil && owners[source.Name].ambiguous {
					continue
				}
				sources[source.Name] = source
			}
		}
	}
	for key, owner := range c.pcieOwners {
		_, unsupported := c.unsupportedNetDevs[owner]
		if source, ok := sources[owner]; !ok || source.PCIAddr != key.pci || unsupported {
			delete(c.pcieOwners, key)
		}
	}
	names := make([]string, 0, len(sources))
	for name := range sources {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		if ctx.Err() != nil {
			return
		}
		if _, skip := c.unsupportedNetDevs[name]; skip {
			continue
		}
		c.readNetDevStatsWithCache(ctx, name, cache)
	}
	// A successful dump can confirm that a field disappeared. A read error
	// cannot, so retain ownership on transient failures.
	for key, owner := range c.pcieOwners {
		if entry, ok := cache[owner]; ok && entry.err == nil {
			if _, present := entry.stats[key.stat]; !present {
				delete(c.pcieOwners, key)
			}
		}
	}
	for _, name := range names {
		entry, ok := cache[name]
		if !ok || entry.err != nil {
			continue
		}
		stats := entry.stats
		pci := sources[name].PCIAddr
		if !isPCIFunctionBDF(pci) {
			continue
		}
		for stat := range stats {
			key := pcieCounter{pci, stat}
			if isPCIeStat(stat) && c.pcieOwners[key] == "" {
				c.pcieOwners[key] = name
			}
		}
	}
}

type netDevPortOwner struct {
	device           string
	port             int
	exact, ambiguous bool
}

// A member advertised by several logical ports belongs to its PCI-matched
// RDMA port when unique; otherwise report ambiguity rather than label by order.
func netDevPortOwners(devices []rdma.Device) map[string]netDevPortOwner {
	owners := make(map[string]netDevPortOwner)
	for _, device := range devices {
		if device.IsVF {
			continue
		}
		for _, port := range device.Ports {
			if port.Attributes.LinkLayer != "Ethernet" {
				continue
			}
			for _, source := range port.Attributes.StatsNetDevs {
				candidate := netDevPortOwner{device: device.Name, port: port.ID, exact: isPCIFunctionBDF(source.PCIAddr) && source.PCIAddr == device.PCIAddr}
				old, exists := owners[source.Name]
				if !exists || (candidate.exact && !old.exact) {
					owners[source.Name] = candidate
					continue
				}
				if candidate.exact == old.exact && (candidate.device != old.device || candidate.port != old.port) {
					old.ambiguous = true
					owners[source.Name] = old
				}
			}
		}
	}
	return owners
}
