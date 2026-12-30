// Copyright 2026 Authors of unifabric-io
// SPDX-License-Identifier: Apache-2.0

//go:build linux

package rdmascraper

import (
	"fmt"
	"strings"

	"github.com/containernetworking/plugins/pkg/ns"
	"github.com/safchain/ethtool"
)

// rxLane accepts only canonical decimal lane numbers to keep label values unique.
func rxLane(stat string) (string, bool) {
	n, ok := strings.CutPrefix(stat, "rx_err_lane_")
	if !ok {
		return "", false
	}
	n, ok = strings.CutSuffix(n, "_phy")
	if !ok || n == "" || (len(n) > 1 && n[0] == '0') {
		return "", false
	}
	for _, c := range n {
		if c < '0' || c > '9' {
			return "", false
		}
	}
	return n, true
}

// Keep port-level PCS, FCS and RX discard detail. Generic symbol errors,
// TX discards and link-down events already have RDMA sysfs counterparts.
func phyMetric(stat string) (name, lane string) {
	switch stat {
	case "rx_pcs_symbol_err_phy", "rx_crc_errors_phy", "rx_discards_phy":
		return stat + "_total", ""
	}
	if n, ok := rxLane(stat); ok {
		return rxLaneErrorsMetric, n
	}
	return "", ""
}

func selectEthtoolStats(stats map[string]uint64) map[string]uint64 {
	selected := make(map[string]uint64)
	for name, value := range stats {
		if metric, _ := phyMetric(name); metric != "" || isPriorityMetric(name) {
			selected[name] = value
		}
	}
	return selected
}

// readEthtoolStats enters netnsPath once for all requested interfaces.
func readEthtoolStats(netnsPath string, ifnames []string) (map[string]ethtoolStatsResult, error) {
	results := make(map[string]ethtoolStatsResult, len(ifnames))
	err := ns.WithNetNSPath(netnsPath, func(ns.NetNS) error {
		et, err := ethtool.NewEthtool()
		if err != nil {
			return fmt.Errorf("init ethtool: %w", err)
		}
		defer et.Close()

		for _, ifname := range ifnames {
			stats, err := et.Stats(ifname)
			if err != nil {
				results[ifname] = ethtoolStatsResult{err: err}
				continue
			}
			results[ifname] = ethtoolStatsResult{stats: selectEthtoolStats(stats)}
		}
		return nil
	})
	return results, err
}
