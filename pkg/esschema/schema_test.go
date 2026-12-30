// Copyright 2026 Authors of unifabric-io
// SPDX-License-Identifier: Apache-2.0

package esschema

import (
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestRunTLS(t *testing.T) {
	var paths []string
	bodies := map[string]string{}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, ok := r.BasicAuth()
		if !ok || user != "setup" || pass != "example" || r.Method != "PUT" || r.Header.Get("Content-Type") != "application/json" {
			t.Errorf("unexpected schema request")
			w.WriteHeader(401)
			return
		}
		data, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		if old, seen := bodies[r.URL.Path]; seen && old != string(data) {
			t.Errorf("payload changed for %s", r.URL.Path)
		}
		bodies[r.URL.Path] = string(data)
		paths = append(paths, r.URL.Path)
		fmt.Fprint(w, `{"acknowledged":true}`)
	}))
	defer server.Close()
	ca := filepath.Join(t.TempDir(), "ca.crt")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ES_USER", "setup")
	t.Setenv("ES_PASSWORD", "example")
	t.Setenv("ES_CA_FILE", ca)
	t.Setenv("ES_SCHEMA_CONFIG", fmt.Sprintf(`{"endpoint":"%s/","refreshInterval":"15s","sflow":{"index":"switch-flows","ilm":{"rolloverMaxAge":"12h","rolloverMaxPrimaryShardSize":"5gb","deleteMinAge":"7d"}}}`, server.URL))
	for range 2 {
		if err := Run(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	expected := []string{"/_ilm/policy/switch-flows", "/_index_template/switch-flows"}
	if !slices.Equal(paths, append(expected, expected...)) {
		t.Fatalf("unexpected requests %v", paths)
	}
	for i, fields := range [][]string{
		{`"max_age":"12h"`, `"max_primary_shard_size":"5gb"`, `"min_age":"7d"`},
		{`"index_patterns":["switch-flows"]`, `"data_stream":{}`, `"index.lifecycle.name":"switch-flows"`,
			`"index.refresh_interval":"15s"`, `"sampler_ip":{"type":"keyword"}`, `"scaled_bytes":{"type":"long"}`},
	} {
		for _, field := range fields {
			if !strings.Contains(bodies[expected[i]], field) {
				t.Errorf("missing %s", field)
			}
		}
	}
	t.Setenv("ES_CA_FILE", "")
	if err := Run(t.Context()); err == nil {
		t.Fatal("accepted an untrusted server")
	}
}

func TestStreamSelection(t *testing.T) {
	for _, both := range []bool{false, true} {
		var paths []string
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			paths = append(paths, r.URL.Path)
			if r.URL.Path == "/_index_template/unifabric-node-ebpf-flow" {
				var body struct {
					Template struct{ Mappings json.RawMessage }
				}
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil || !strings.Contains(string(body.Template.Mappings), `"qpn":{"type":"integer"}`) {
					t.Error("missing RDMA mapping")
				}
			}
			fmt.Fprint(w, `{"acknowledged":true}`)
		}))
		defer server.Close()
		cfg := config{Endpoint: server.URL, RefreshInterval: "30s", RDMA: testStream("unifabric-node-ebpf-flow")}
		want := []string{"/_ilm/policy/unifabric-node-ebpf-flow", "/_index_template/unifabric-node-ebpf-flow"}
		if both {
			cfg.SFlow = testStream("sflow")
			want = append([]string{"/_ilm/policy/sflow", "/_index_template/sflow"}, want...)
		}
		if err := cfg.apply(t.Context(), "", "", ""); err != nil || !slices.Equal(paths, want) {
			t.Fatalf("requests %v, err %v", paths, err)
		}
	}
}

func testStream(name string) *stream {
	s := &stream{Index: name}
	s.ILM.MaxAge = "1d"
	s.ILM.MaxSize = "10gb"
	s.ILM.DeleteAge = "3d"
	return s
}

func TestFailuresStopBeforeTemplate(t *testing.T) {
	for _, code := range []int{200, 307, 403, 503} {
		var calls int
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls++
			w.Header().Set("Location", "/elsewhere")
			w.WriteHeader(code)
			fmt.Fprint(w, `{"acknowledged":false}`)
		}))
		cfg := config{Endpoint: srv.URL, RefreshInterval: "30s", SFlow: testStream("sflow")}
		for _, bad := range []string{"*", "bad/name", "..", "sflow"} {
			cfg.RDMA = testStream(bad)
			if err := cfg.apply(t.Context(), "", "", ""); err == nil {
				t.Fatalf("accepted %s", bad)
			}
		}
		cfg.RDMA = nil
		if err := cfg.apply(t.Context(), "setup", "example", ""); err == nil || strings.Contains(err.Error(), "example") {
			t.Fatalf("status %d: %v", code, err)
		}
		srv.Close()
		if calls != 1 {
			t.Fatalf("expected one policy request, got %d", calls)
		}
	}
}
