// Copyright 2026 Authors of unifabric-io
// SPDX-License-Identifier: Apache-2.0

package ib

import (
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestDiscoverSwitchSystems(t *testing.T) {
	blocks := []string{
		`sysimgguid=0xA # synthetic system
switchguid=0x1(1)
Switch 5 "S-1" # "alpha"
[1] "H-1"[1] # "worker port1"
[2] "H-1"[2] # "worker port1"
[3] "S-2"[1] # "beta"
[4] "S-3"[1] # "alpha"
[5] "H-3"[1] # "other port1"`,
		`sysimgguid=0x000000000000000a
Switch 3 "S-2" # "beta"
[1] "S-1"[3] # "alpha"
[2] "H-2"[1] # "worker port2"
[3] "S-3"[2] # "alpha"`,
		`sysimgguid=0xb
Switch 2 "S-3" # "alpha"
[1] "S-1"[4] # "alpha"
[2] "S-2"[3] # "beta"`,
		`Ca 2 "H-1" # "worker port1"`,
		`Ca 1 "H-2" # "worker port2"`,
		`Ca 1 "H-3" # "other port1"`,
	}
	const a, b = "S-000000000000000a", "S-000000000000000b"
	want := []*Discovered{
		{ID: a, Name: "alpha", Nodes: map[string]int32{"worker.example": 3}, Switches: map[string]int32{b: 2}},
		{ID: b, Name: "alpha", Nodes: map[string]int32{}, Switches: map[string]int32{a: 2}},
	}
	for range 2 {
		got, err := Discover([]byte(strings.Join(blocks, "\n\n")), map[string]bool{"worker.example": true})
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != len(want) {
			t.Fatalf("got %d systems, want %d", len(got), len(want))
		}
		for i, sw := range got {
			if !reflect.DeepEqual(sw, want[i]) {
				t.Errorf("got %+v, want %+v", sw, want[i])
			}
		}
		slices.Reverse(blocks)
	}
}

func TestDiscoverSingleSwitchIdentity(t *testing.T) {
	const member = "S-0000000000000001"
	for _, header := range []string{
		"", "sysimgguid=0x0", "sysimgguid=0x1", "sysimgguid=0x2z",
		"sysimgguid=0x10000000000000000", "sysimgguid=0xff\n\n",
		"sysimgguid=0xff\nCa 1 \"H-1\" # \"worker port1\"",
	} {
		t.Run(header, func(t *testing.T) {
			got, err := Discover([]byte(header+`
Switch 1 "S-0000000000000001" # "solo"`), nil)
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != 1 || got[0].ID != member {
				t.Fatalf("expected a single switch with ID %s for %q", member, header)
			}
		})
	}
}
