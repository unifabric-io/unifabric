// Copyright 2026 Authors of unifabric-io
// SPDX-License-Identifier: Apache-2.0

//go:build linux

package rdmascraper

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
)

func (s *RuntimeScraper) collectHost(ctx context.Context, snapshot *ScrapeSnapshot) hostCollection {
	if err := ctx.Err(); err != nil {
		snapshot.AddWarning(scrapeWarning(MetricScopeHost, "", "", "", "", "host scrape skipped because context is done", err))
		return hostCollection{}
	}

	var collection hostCollection
	collect := func() error {
		var err error
		collection, err = s.collectHostSysfs(snapshot)
		return err
	}

	if s.paths.hostMountNSPID > 0 {
		var collectErr error
		nsErr := withMountNamespace(s.paths.hostProcPath, s.paths.hostMountNSPID, func() error {
			collectErr = collect()
			return nil
		})
		if nsErr != nil {
			snapshot.AddWarning(scrapeWarning(MetricScopeHost, "", "", "", s.hostMountNamespacePath(), "failed to enter host mount namespace", nsErr))
			if err := collect(); err != nil {
				snapshot.AddWarning(scrapeWarning(MetricScopeHost, "", "", "", s.paths.infinibandClassPath, "failed to collect host RDMA metrics", err))
			}
		} else if collectErr != nil {
			snapshot.AddWarning(scrapeWarning(MetricScopeHost, "", "", "", s.paths.infinibandClassPath, "failed to collect host RDMA metrics", collectErr))
		}
	} else if err := collect(); err != nil {
		snapshot.AddWarning(scrapeWarning(MetricScopeHost, "", "", "", s.paths.infinibandClassPath, "failed to collect host RDMA metrics", err))
	}

	s.collectHostEthtool(snapshot, collection)
	return collection
}

func (s *RuntimeScraper) collectHostSysfs(snapshot *ScrapeSnapshot) (hostCollection, error) {
	pciToIfname := s.buildPciToIfnameMap()
	pciToPfIfname := s.buildPciToPfIfnameMap()
	collection := hostCollection{
		pciToPfIfname:   pciToPfIfname,
		physicalIfnames: make(map[string]bool),
	}

	devices, err := os.ReadDir(s.paths.infinibandClassPath)
	if err != nil {
		return collection, fmt.Errorf("list infiniband devices: %w", err)
	}

	for _, dev := range devices {
		deviceName := dev.Name()
		ifname, err := s.getIfNameForInfinibandDevice(deviceName, pciToIfname)
		if err != nil {
			snapshot.AddWarning(scrapeWarning(MetricScopeHost, deviceName, "", "", s.devicePath(deviceName, "device"), "no matching netdev for infiniband device", err))
		}
		parentIfname := s.resolveParentIfname(ifname, pciToPfIfname)
		if ifname != "" && parentIfname == ifname && !slices.Contains(collection.rootIfnames, ifname) {
			collection.rootIfnames = append(collection.rootIfnames, ifname)
			collection.physicalIfnames[ifname] = s.isPhysicalNIC(ifname)
		}
		// A VF whose netdev is still visible here is not attached to any pod: it carries
		// no traffic, and pod VFs are scraped through the pod netns instead.
		if ifname != "" && parentIfname != ifname {
			continue
		}

		ports, err := s.readRDMAPorts(deviceName)
		if err != nil {
			snapshot.AddWarning(scrapeWarning(MetricScopeHost, deviceName, ifname, "", s.devicePath(deviceName, "ports"), "failed to list RDMA ports", err))
			continue
		}
		snapshot.Devices.AddDevice(RDMADevice{
			Name:         deviceName,
			Provider:     rdmaDeviceProvider(deviceName),
			Ifname:       ifname,
			ParentIfname: parentIfname,
			Ports:        ports,
		})

		s.collectDeviceTOS(snapshot, deviceName, ifname, parentIfname)
		for _, port := range ports {
			s.collectCounterDirectory(snapshot, deviceName, ifname, parentIfname, port.Name, MetricSourceHWCounters)
			s.collectCounterDirectory(snapshot, deviceName, ifname, parentIfname, port.Name, MetricSourceCounters)
			s.collectInterfaceSamples(snapshot, deviceName, ifname, parentIfname, port.Name)
		}
	}

	return collection, nil
}

func (s *RuntimeScraper) readRDMAPorts(device string) ([]RDMAPort, error) {
	portsPath := s.devicePath(device, "ports")
	portEntries, err := os.ReadDir(portsPath)
	if err != nil {
		return nil, err
	}
	ports := make([]RDMAPort, 0, len(portEntries))
	for _, port := range portEntries {
		ports = append(ports, RDMAPort{Name: port.Name()})
	}
	return ports, nil
}

func (s *RuntimeScraper) collectCounterDirectory(snapshot *ScrapeSnapshot, device, ifname, parentIfname, port string, source MetricSource) {
	dirPath := s.counterDirectoryPath(device, port, source)
	files, err := os.ReadDir(dirPath)
	if err != nil {
		if !os.IsNotExist(err) && !os.IsPermission(err) {
			snapshot.AddWarning(scrapeWarning(MetricScopeHost, device, ifname, port, dirPath, "failed to list RDMA counter directory", err))
		}
		return
	}

	for _, f := range files {
		if !f.Type().IsRegular() {
			continue
		}
		valuePath := filepath.Join(dirPath, f.Name())
		value, ok := readCounterValue(valuePath)
		if !ok {
			continue
		}
		snapshot.AddSample(s.hostSample(f.Name(), value, source, device, ifname, parentIfname, port, ""))
	}
}

func (s *RuntimeScraper) collectInterfaceSamples(snapshot *ScrapeSnapshot, device, ifname, parentIfname, port string) {
	for _, spec := range []struct {
		name string
		path string
		read func(string) (float64, error)
	}{
		{name: "port_speed_mbps", path: s.netDevicePath(ifname, "speed"), read: readFloatFile},
		{name: "port_mtu", path: s.netDevicePath(ifname, "mtu"), read: readFloatFile},
		{name: "port_oper_state", path: s.netDevicePath(ifname, "operstate"), read: readOperStateFile},
	} {
		value, err := spec.read(spec.path)
		if err != nil {
			snapshot.AddWarning(scrapeWarning(MetricScopeHost, device, ifname, port, spec.path, "failed to collect interface metric", err))
			continue
		}
		snapshot.AddSample(s.hostSample(spec.name, value, MetricSourceInterface, device, ifname, parentIfname, port, ""))
	}
}

// collectDeviceTOS reads /sys/class/infiniband/<dev>/tc/<port>/traffic_class.
func (s *RuntimeScraper) collectDeviceTOS(snapshot *ScrapeSnapshot, device, ifname, parentIfname string) {
	path := s.devicePath(device, "tc", "1", "traffic_class")
	value, err := readDeviceTOS(path)
	if err != nil {
		if !os.IsNotExist(err) {
			snapshot.AddWarning(scrapeWarning(MetricScopeHost, device, ifname, "", path, "failed to read or parse RDMA device ToS", err))
		}
		snapshot.AddSample(s.hostSample("rdma_device_tos", 0, MetricSourceDevice, device, ifname, parentIfname, "", ""))
		return
	}
	snapshot.AddSample(s.hostSample("rdma_device_tos", value, MetricSourceDevice, device, ifname, parentIfname, "", ""))
}

// Check in the host mount namespace. A VF with a missing PF also resolves
// to itself, and representors may share the PF's PCI device.
func (s *RuntimeScraper) isPhysicalNIC(ifname string) bool {
	bus, err := os.Readlink(s.netDevicePath(ifname, "device", "subsystem"))
	if err != nil || filepath.Base(bus) != "pci" {
		return false
	}
	if _, err := os.Lstat(s.netDevicePath(ifname, "device", "physfn")); !os.IsNotExist(err) {
		return false
	}
	// mlx5 switchdev uses p<N> for uplinks and pf<N>vf<M> etc. for representors.
	port, err := os.ReadFile(s.netDevicePath(ifname, "phys_port_name"))
	if err != nil {
		return os.IsNotExist(err) || errors.Is(err, syscall.EOPNOTSUPP)
	}
	n, ok := strings.CutPrefix(strings.TrimSpace(string(port)), "p")
	_, err = strconv.ParseUint(n, 10, 32)
	return ok && err == nil
}

// Read priority and physical port and lane counters once per root netdev, even when
// multiple RDMA devices (including SMI devices) share it.
func (s *RuntimeScraper) collectHostEthtool(snapshot *ScrapeSnapshot, collection hostCollection) {
	rootIfnames := collection.rootIfnames
	if s.paths.hostNetNSPath == "" || len(rootIfnames) == 0 {
		return
	}

	netns := netnsRef{id: hostNetNSID, path: s.paths.hostNetNSPath}
	results, err := s.ethtoolStats.Stats(netns, rootIfnames)
	if err != nil {
		snapshot.AddWarning(scrapeWarning(MetricScopeHost, "", "", "", s.paths.hostNetNSPath, "failed to enter host net namespace", err))
	}
	for _, ifname := range rootIfnames {
		result, ok := results[ifname]
		if !ok {
			continue
		}
		if result.err != nil {
			snapshot.AddWarning(scrapeWarning(MetricScopeHost, "", ifname, "", s.paths.hostNetNSPath, "failed to read ethtool stats", result.err))
			continue
		}
		for statName, statValue := range result.stats {
			if metric, lane := phyMetric(statName); metric != "" {
				if !collection.physicalIfnames[ifname] {
					continue
				}
				sample := s.hostSample(metric, float64(statValue), MetricSourceEthtool, "", ifname, ifname, "", "")
				sample.Lane = lane
				sample.HostPHY = true
				snapshot.AddSample(sample)
				continue
			}
			name, priority, ok := extractPriorityMetric(statName)
			if !ok {
				continue
			}
			snapshot.AddSample(s.hostSample(name, float64(statValue), MetricSourceEthtool, "", ifname, ifname, "", strconv.Itoa(priority)))
		}
	}
}

func (s *RuntimeScraper) hostSample(name string, value float64, source MetricSource, device, ifname, parentIfname, port, priority string) MetricSample {
	return MetricSample{
		Name:         name,
		Value:        value,
		Scope:        MetricScopeHost,
		Source:       source,
		Device:       device,
		Ifname:       ifname,
		ParentIfname: parentIfname,
		Port:         port,
		Priority:     priority,
		IsRoot:       ifname != "" && ifname == parentIfname,
		Kind:         interfaceKind(s.kindMatcher, ifname, parentIfname),
	}
}

func (s *RuntimeScraper) buildPciToIfnameMap() map[string]string {
	m := make(map[string]string)
	entries, err := os.ReadDir(s.paths.netClassPath)
	if err != nil {
		return m
	}
	for _, entry := range entries {
		ifname := entry.Name()
		if shouldSkipNetDevice(ifname) {
			continue
		}
		devPath := s.netDevicePath(ifname, "device")
		absPci, err := filepath.EvalSymlinks(devPath)
		if err != nil {
			continue
		}
		m[absPci] = ifname
	}
	return m
}

func (s *RuntimeScraper) buildPciToPfIfnameMap() map[string]string {
	m := make(map[string]string)
	entries, err := os.ReadDir(s.paths.netClassPath)
	if err != nil {
		return m
	}
	for _, entry := range entries {
		ifname := entry.Name()
		if shouldSkipNetDevice(ifname) {
			continue
		}
		devPath := s.netDevicePath(ifname, "device")
		absPci, err := filepath.EvalSymlinks(devPath)
		if err != nil {
			continue
		}
		physfnPath := filepath.Join(devPath, "physfn")
		if _, err := os.Lstat(physfnPath); os.IsNotExist(err) {
			m[absPci] = ifname
		}
	}
	return m
}

func (s *RuntimeScraper) getIfNameForInfinibandDevice(device string, pciToIfname map[string]string) (string, error) {
	if ifname, ok := s.getIfNameFromGIDAttrs(device); ok {
		return ifname, nil
	}

	devicePath := s.devicePath(device, "device")
	absPciPath, err := filepath.EvalSymlinks(devicePath)
	if err != nil {
		return "", err
	}
	ifname, ok := pciToIfname[absPciPath]
	if !ok {
		return "", fmt.Errorf("no matching netdev for %s", device)
	}
	return ifname, nil
}

func (s *RuntimeScraper) getIfNameFromGIDAttrs(device string) (string, bool) {
	ports, err := s.readRDMAPorts(device)
	if err != nil {
		return "", false
	}

	for _, port := range ports {
		ndevsPath := s.devicePath(device, "ports", port.Name, "gid_attrs", "ndevs")
		entries, err := os.ReadDir(ndevsPath)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			content, err := os.ReadFile(filepath.Join(ndevsPath, entry.Name()))
			if err != nil {
				continue
			}
			ifname := strings.TrimSpace(string(content))
			if ifname == "" {
				continue
			}
			if _, err := os.Stat(s.netDevicePath(ifname)); err != nil {
				continue
			}
			return ifname, true
		}
	}
	return "", false
}

func (s *RuntimeScraper) resolveParentIfname(ifname string, pciToPfIfname map[string]string) string {
	parentIfname := ifname
	if ifname == "" {
		return parentIfname
	}

	physfnPath := s.netDevicePath(ifname, "device", "physfn")
	pfPciPath, err := filepath.EvalSymlinks(physfnPath)
	if err == nil {
		if pfIfname, ok := pciToPfIfname[pfPciPath]; ok {
			parentIfname = pfIfname
		}
	}
	return parentIfname
}

func shouldSkipNetDevice(ifname string) bool {
	return ifname == "lo" || strings.HasPrefix(ifname, "cali")
}

func rdmaDeviceProvider(device string) DeviceProvider {
	switch {
	case strings.HasPrefix(device, "mlx5_"):
		return DeviceProviderMLX5
	case strings.HasPrefix(device, "rxe_"):
		return DeviceProviderRXE
	default:
		return DeviceProviderUnknown
	}
}

func extractPriorityMetric(statName string) (name string, priority int, ok bool) {
	if !isPriorityMetric(statName) {
		return "", 0, false
	}

	parts := strings.Split(statName, "_")
	if len(parts) != 3 {
		return "", 0, false
	}
	rawPriority := parts[1]
	if !strings.HasPrefix(rawPriority, "prio") {
		return "", 0, false
	}
	priority, err := strconv.Atoi(strings.TrimPrefix(rawPriority, "prio"))
	if err != nil {
		return "", 0, false
	}
	return parts[0] + "_" + parts[2], priority, true
}

func isPriorityMetric(statName string) bool {
	if len(statName) == 14 {
		return (strings.HasPrefix(statName, "rx_prio") || strings.HasPrefix(statName, "tx_prio")) && strings.HasSuffix(statName, "_pause")
	}
	if len(statName) == 17 {
		return (strings.HasPrefix(statName, "rx_prio") || strings.HasPrefix(statName, "tx_prio")) && strings.HasSuffix(statName, "_discards")
	}
	return false
}

func scrapeWarning(scope MetricScope, device, ifname, port, path, message string, err error) ScrapeWarning {
	warning := ScrapeWarning{
		Scope:   scope,
		Device:  device,
		Ifname:  ifname,
		Port:    port,
		Path:    path,
		Message: message,
	}
	if err != nil {
		warning.Error = err.Error()
	}
	return warning
}
