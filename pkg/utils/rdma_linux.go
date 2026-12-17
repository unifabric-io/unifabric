// Copyright 2026 Authors of unifabric-io
// SPDX-License-Identifier: Apache-2.0

//go:build linux

package utils

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/Mellanox/rdmamap"
	"github.com/vishvananda/netlink"
	"github.com/vishvananda/netlink/nl"
	"golang.org/x/sys/unix"
)

const sysClassInfinibandDevicePath = "/sys/class/infiniband"

func GetRdmaInterfaces() ([]string, error) {
	links, err := netlink.LinkList()
	if err != nil {
		return nil, err
	}

	var interfaces []string
	for _, l := range links {
		if !IsSupportedRdmaNetdeviceType(l.Type()) {
			continue
		}
		if IsSriovVfForNetDev(l.Attrs().Name) {
			continue
		}
		if _, err := GetRdmaDeviceForNetdevice(l.Attrs().Name); err != nil {
			continue
		}
		interfaces = append(interfaces, l.Attrs().Name)
	}
	return interfaces, nil
}

func GetRdmaDeviceForNetdevice(netdevName string) (string, error) {
	var candidates []string
	if rdmaDevice, err := rdmamap.GetRdmaDeviceForNetdevice(netdevName); err == nil && rdmaDevice != "" {
		candidates = appendUniqueRdmaDevice(candidates, rdmaDevice)
	}

	sysfsDevices, sysfsErr := getRdmaDeviceNamesForNetdeviceBySysfsDevice(netdevName)
	if sysfsErr == nil {
		for _, rdmaDevice := range sysfsDevices {
			candidates = appendUniqueRdmaDevice(candidates, rdmaDevice)
		}
	}
	if len(candidates) == 0 {
		if sysfsErr != nil {
			return "", sysfsErr
		}
		return "", fmt.Errorf("rdma device not found for netdev %s", netdevName)
	}

	typesByName, typeErr := getRdmaDeviceTypeByName()
	if typeErr != nil {
		typesByName = nil
	}
	if rdmaDevice := firstNonSMIRdmaDevice(candidates, typesByName); rdmaDevice != "" {
		return rdmaDevice, nil
	}
	if typeErr != nil {
		return "", fmt.Errorf("no non-SMI RDMA device found for netdev %s; query device types: %w", netdevName, typeErr)
	}
	return "", fmt.Errorf("no non-SMI RDMA device found for netdev %s", netdevName)
}

func getRdmaDeviceForNetdeviceBySysfsDeviceFromPaths(netdevName, sysClassNetPath, sysClassInfinibandPath string) (string, error) {
	devices, err := getRdmaDeviceNamesForNetdeviceBySysfsDeviceFromPaths(netdevName, sysClassNetPath, sysClassInfinibandPath)
	if err != nil {
		return "", err
	}
	if len(devices) == 0 {
		return "", fmt.Errorf("rdma device not found for netdev %s", netdevName)
	}
	return devices[0], nil
}

func getRdmaDeviceNamesForNetdeviceBySysfsDevice(netdevName string) ([]string, error) {
	return getRdmaDeviceNamesForNetdeviceBySysfsDeviceFromPaths(netdevName, SysClassNetDevicePath, sysClassInfinibandDevicePath)
}

func getRdmaDeviceNamesForNetdeviceBySysfsDeviceFromPaths(netdevName, sysClassNetPath, sysClassInfinibandPath string) ([]string, error) {
	netdevDevicePath, err := filepath.EvalSymlinks(filepath.Join(sysClassNetPath, netdevName, "device"))
	if err != nil {
		return nil, err
	}

	entries, err := os.ReadDir(sysClassInfinibandPath)
	if err != nil {
		return nil, err
	}
	var devices []string
	for _, entry := range entries {
		rdmaDevicePath, err := filepath.EvalSymlinks(filepath.Join(sysClassInfinibandPath, entry.Name(), "device"))
		if err != nil {
			continue
		}
		if rdmaDevicePath == netdevDevicePath {
			devices = append(devices, entry.Name())
		}
	}
	return devices, nil
}

func appendUniqueRdmaDevice(devices []string, name string) []string {
	for _, device := range devices {
		if device == name {
			return devices
		}
	}
	return append(devices, name)
}

func firstNonSMIRdmaDevice(candidates []string, typesByName map[string]uint8) string {
	for _, candidate := range candidates {
		if deviceType, ok := typesByName[candidate]; ok && deviceType == rdmaDeviceTypeSMI {
			continue
		}
		if strings.HasPrefix(strings.ToLower(candidate), "smi") {
			continue
		}
		return candidate
	}
	return ""
}

const (
	rdmaNLDevAttrDeviceType = 99
	rdmaDeviceTypeSMI       = 1
	rdmaNLATypeMask         = 0x3fff
)

func getRdmaDeviceTypeByName() (map[string]uint8, error) {
	proto := (nl.RDMA_NL_NLDEV << nl.RDMA_NL_GET_CLIENT_SHIFT) | nl.RDMA_NLDEV_CMD_GET
	req := nl.NewNetlinkRequest(proto, unix.NLM_F_ACK|unix.NLM_F_DUMP)
	messages, err := req.Execute(unix.NETLINK_RDMA, 0)
	if err != nil {
		return nil, fmt.Errorf("dump RDMA device types via Netlink: %w", err)
	}

	typesByName := make(map[string]uint8, len(messages))
	for _, message := range messages {
		attrs, err := nl.ParseRouteAttr(message)
		if err != nil {
			return nil, fmt.Errorf("parse RDMA device attributes: %w", err)
		}
		name := ""
		var deviceType uint8
		hasDeviceType := false
		for _, attr := range attrs {
			switch attr.Attr.Type & rdmaNLATypeMask {
			case nl.RDMA_NLDEV_ATTR_DEV_NAME:
				name = strings.TrimRight(string(attr.Value), "\x00")
			case rdmaNLDevAttrDeviceType:
				if len(attr.Value) < 1 {
					return nil, fmt.Errorf("malformed RDMA device type attribute")
				}
				deviceType = attr.Value[0]
				hasDeviceType = true
			}
		}
		if name != "" && hasDeviceType {
			typesByName[name] = deviceType
		}
	}
	return typesByName, nil
}
