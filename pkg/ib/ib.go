// Copyright 2026 Authors of unifabric-io
// SPDX-License-Identifier: Apache-2.0

// Package ib parses ibnetdiscover output.
//
// The line formats, switch name extraction and node name resolution follow
// github.com/dsx-ai-factory/topograph pkg/ib/ib.go (Apache-2.0,
// Copyright (c) 2024, NVIDIA CORPORATION. All rights reserved.), v1.1.0, so the
// results stay compatible with the labels Topograph writes.
package ib

import (
	"bufio"
	"bytes"
	"cmp"
	"fmt"
	"maps"
	"net"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

var (
	reEmptyLine  = regexp.MustCompile(`^\s*$`)
	reSystemGUID = regexp.MustCompile(`^\s*sysimgguid\s*=\s*0[xX]([[:xdigit:]]+)\s*(?:#.*)?$`)
	reHCA        = regexp.MustCompile(`^Ca\s+\d+\s+"([^"]+)"\s+# "([^"]+)"`)
	reSwitch     = regexp.MustCompile(`^Switch\s+\d+\s+"([^"]+)"\s+# "([^"]+)"`)
	reConn       = regexp.MustCompile(`^\[\d+\]\s+"([^"]+)"\[\d+\](\([0-9a-f]+\))?\s+# "([^"]+)"`)
	reSwitchName = regexp.MustCompile(`^[^;:]+;([^;:]+):[^;:]+$`)
	reNodeName   = regexp.MustCompile(`^(\S+)\s\S+$`)
)

// Switch is one switch block of the ibnetdiscover output.
type Switch struct {
	ID   string
	Name string
	// SystemImageGUID uses the same S- prefix as ID, or is empty if unavailable.
	SystemImageGUID string
	// Links counts the links to each remote GUID (switch or HCA).
	Links map[string]int32
}

func (sw *Switch) systemID() string {
	return cmp.Or(sw.SystemImageGUID, sw.ID)
}

// Discovered represents a switch system and its external connections.
type Discovered struct {
	// ID is the System Image GUID, falling back to the Switch GUID.
	ID   string
	Name string
	// Nodes maps a cluster Node name to the number of links.
	Nodes map[string]int32
	// Switches maps the GUID of a neighbor switch to the number of links.
	Switches map[string]int32
}

// Discover parses the ibnetdiscover output and returns every switch with its
// links to the given cluster Nodes and to other switches. Hosts that do not
// match a cluster Node are dropped, like in Topograph.
func Discover(data []byte, clusterNodes map[string]bool) ([]*Discovered, error) {
	switches, hca, err := Parse(data)
	if err != nil {
		return nil, err
	}
	hca = ResolveNodeNames(hca, clusterNodes)

	// Links refer to individual switch nodes, so keep the original GUID index
	// while translating both ends to system IDs. Visit members in GUID order
	// to pick the first nonempty name consistently across scans.
	systems := make(map[string]*Discovered)
	for _, member := range slices.Sorted(maps.Keys(switches)) {
		sw := switches[member]
		id := sw.systemID()
		d := systems[id]
		if d == nil {
			d = &Discovered{ID: id, Nodes: map[string]int32{}, Switches: map[string]int32{}}
			systems[id] = d
		}
		d.Name = cmp.Or(d.Name, sw.Name)
		for id, links := range sw.Links {
			if node, ok := hca[id]; ok {
				if clusterNodes[node] {
					d.Nodes[node] += links
				}
				continue
			}
			if remote := switches[id]; remote != nil && remote.systemID() != d.ID {
				d.Switches[remote.systemID()] += links
			}
		}
	}
	result := slices.SortedFunc(maps.Values(systems), func(a, b *Discovered) int { return strings.Compare(a.ID, b.ID) })
	return result, nil
}

// Parse processes the output of ibnetdiscover. It returns the switches by GUID
// and the HCA GUID to host name mapping.
func Parse(data []byte) (map[string]*Switch, map[string]string, error) {
	switches := make(map[string]*Switch)
	hca := make(map[string]string)
	var entry *Switch
	var systemGUID string

	scanner := bufio.NewScanner(bytes.NewReader(data))
	for scanner.Scan() {
		line := scanner.Text()

		if strings.HasPrefix(line, "#") {
			continue
		}

		if reEmptyLine.MatchString(line) {
			entry, systemGUID = nil, ""
			continue
		}

		// sysimgguid precedes the node header for both switches and HCAs.
		if strings.HasPrefix(strings.TrimSpace(line), "sysimgguid") {
			entry, systemGUID = nil, ""
			if match := reSystemGUID.FindStringSubmatch(line); match != nil {
				if guid, err := strconv.ParseUint(match[1], 16, 64); err == nil && guid != 0 {
					systemGUID = fmt.Sprintf("S-%016x", guid)
				}
			}
			continue
		}

		if match := reHCA.FindStringSubmatch(line); len(match) != 0 {
			entry, systemGUID = nil, ""
			if nodeName := extractNodeName(match[2]); len(nodeName) != 0 {
				hca[match[1]] = nodeName
			}
			continue
		}

		if match := reSwitch.FindStringSubmatch(line); len(match) != 0 {
			entry = &Switch{
				ID:              match[1],
				Name:            extractSwitchName(match[2]),
				SystemImageGUID: systemGUID,
				Links:           make(map[string]int32),
			}
			switches[entry.ID] = entry
			systemGUID = ""
			continue
		}

		if match := reConn.FindStringSubmatch(line); len(match) != 0 && entry != nil {
			entry.Links[match[1]]++
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, nil, err
	}
	return switches, hca, nil
}

func extractSwitchName(name string) string {
	if m := reSwitchName.FindStringSubmatch(name); m != nil {
		return m[1]
	}
	if !strings.ContainsAny(name, " ;:") {
		return name
	}
	return ""
}

func extractNodeName(name string) string {
	if m := reNodeName.FindStringSubmatch(name); m != nil {
		return m[1]
	}
	return ""
}

// ResolveNodeNames maps HCA host names to cluster node names.
// The HCA node description usually carries the short host name, while the
// cluster may register nodes by their FQDN, or the other way round. Names that
// match exactly are kept. Otherwise the short names (up to the first dot) are
// compared, if at least one of the two names is short, and a match is used only
// when it identifies exactly one cluster node. Two different FQDNs never match.
//
// A fallback match is also dropped when another HCA reports a different host
// name for the same node, so that a node is never placed under the leaf
// switches of two hosts. Several HCAs reporting the same host name (one host
// with several HCAs) are kept.
func ResolveNodeNames(hca map[string]string, nodesInCluster map[string]bool) map[string]string {
	byShortName := make(map[string][]string)
	for node := range nodesInCluster {
		short := shortHostName(node)
		byShortName[short] = append(byShortName[short], node)
	}

	resolved := make(map[string]string, len(hca))
	reported := make(map[string]map[string]bool)
	fallback := make(map[string]string)
	for id, name := range hca {
		resolved[id] = name
		if nodesInCluster[name] {
			addReported(reported, name, name)
			continue
		}
		var candidates []string
		for _, node := range byShortName[shortHostName(name)] {
			if isShortHostName(name) || isShortHostName(node) {
				candidates = append(candidates, node)
			}
		}
		if len(candidates) == 1 {
			fallback[id] = candidates[0]
			addReported(reported, candidates[0], name)
		}
	}

	for id, node := range fallback {
		if names := reported[node]; len(names) > 1 {
			continue
		}
		resolved[id] = node
	}
	return resolved
}

func addReported(reported map[string]map[string]bool, node, name string) {
	if reported[node] == nil {
		reported[node] = make(map[string]bool)
	}
	reported[node][name] = true
}

func isShortHostName(name string) bool {
	return shortHostName(name) == name
}

func shortHostName(name string) string {
	if net.ParseIP(name) != nil {
		return name
	}
	short, _, _ := strings.Cut(name, ".")
	return short
}
