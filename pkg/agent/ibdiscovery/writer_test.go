// Copyright 2026 Authors of unifabric-io
// SPDX-License-Identifier: Apache-2.0

package ibdiscovery

import (
	"reflect"
	"testing"

	"github.com/unifabric-io/unifabric/pkg/api/v1beta1"
	"github.com/unifabric-io/unifabric/pkg/ib"
)

func TestSwitchSystemNeighbors(t *testing.T) {
	leaf := &ib.Discovered{ID: "S-a", Name: "shared",
		Nodes: map[string]int32{"worker": 3}, Switches: map[string]int32{"S-b": 2}}
	peer := &ib.Discovered{ID: "S-b", Name: "shared"}
	names := switchNames([]*ib.Discovered{leaf, peer})
	if names[leaf.ID] != "shared-s-a" || names[peer.ID] != "shared-s-b" {
		t.Fatalf("unexpected system names: %v", names)
	}
	want := []v1beta1.SwitchNeighbor{
		{RemoteSystemType: v1beta1.SwitchLLDPRemoteSystemTypeKubernetesNode, RemoteSystemName: "worker", LinkCount: 3},
		{RemoteSystemType: v1beta1.SwitchLLDPRemoteSystemTypeSwitch, RemoteSystemName: "shared-s-b", LinkCount: 2},
	}
	if got := neighborsOf(leaf, names); !reflect.DeepEqual(got, want) {
		t.Fatalf("got neighbors %+v, want %+v", got, want)
	}
}
