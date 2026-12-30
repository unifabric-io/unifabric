// Copyright 2026 Authors of unifabric-io
// SPDX-License-Identifier: Apache-2.0

// Package esschema prepares external Elasticsearch data streams before ingestion.
package esschema

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	_ "embed"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"
)

// The ECS exporter flattens attributes to the document root. Keep these
// mappings aligned with pkg/sflow/otel.go and pkg/agent/ebpfflow/otel.go.
//
//go:embed sflow.json
var sflowMapping json.RawMessage

//go:embed rdma.json
var rdmaMapping json.RawMessage

var streamName = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]*$`)

type stream struct {
	Index string `json:"index"`
	ILM   struct {
		MaxAge    string `json:"rolloverMaxAge"`
		MaxSize   string `json:"rolloverMaxPrimaryShardSize"`
		DeleteAge string `json:"deleteMinAge"`
	} `json:"ilm"`
}

type config struct {
	Endpoint        string  `json:"endpoint"`
	RefreshInterval string  `json:"refreshInterval"`
	SFlow           *stream `json:"sflow"`
	RDMA            *stream `json:"rdma"`
}

// Run executes the one-shot Helm hook. Credentials never enter the JSON config.
func Run(ctx context.Context) error {
	var cfg config
	if err := json.Unmarshal([]byte(os.Getenv("ES_SCHEMA_CONFIG")), &cfg); err != nil {
		return fmt.Errorf("decode ES_SCHEMA_CONFIG: %w", err)
	}
	return cfg.apply(ctx, os.Getenv("ES_USER"), os.Getenv("ES_PASSWORD"), os.Getenv("ES_CA_FILE"))
}

func (cfg config) apply(ctx context.Context, user, password, caFile string) error {
	u, err := url.Parse(cfg.Endpoint)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Scheme != "https" && u.Scheme != "http") {
		return fmt.Errorf("invalid Elasticsearch endpoint")
	}
	if cfg.SFlow == nil && cfg.RDMA == nil || cfg.RefreshInterval == "" {
		return fmt.Errorf("a data stream and refresh interval are required")
	}
	if cfg.SFlow != nil && cfg.RDMA != nil && cfg.SFlow.Index == cfg.RDMA.Index {
		return fmt.Errorf("sFlow and RDMA require distinct data streams")
	}
	// Validate all names before updating any policy. In particular, never
	// install a template with a wildcard or a relative URL path.
	for _, s := range []*stream{cfg.SFlow, cfg.RDMA} {
		if s == nil {
			continue
		}
		if len(s.Index) > 255 || !streamName.MatchString(s.Index) {
			return fmt.Errorf("invalid data stream name %q", s.Index)
		}
		if s.ILM.MaxAge == "" || s.ILM.MaxSize == "" || s.ILM.DeleteAge == "" {
			return fmt.Errorf("incomplete ILM policy for %q", s.Index)
		}
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	defer transport.CloseIdleConnections()
	if caFile != "" {
		if u.Scheme != "https" {
			return fmt.Errorf("ES_CA_FILE requires HTTPS")
		}
		pem, err := os.ReadFile(caFile)
		if err != nil {
			return fmt.Errorf("read Elasticsearch CA: %w", err)
		}
		roots := x509.NewCertPool()
		if !roots.AppendCertsFromPEM(pem) {
			return fmt.Errorf("invalid Elasticsearch CA bundle")
		}
		transport.TLSClientConfig = &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}
	}
	client := &http.Client{Transport: transport, Timeout: 30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	put := func(path string, body map[string]any) error {
		payload, err := json.Marshal(body)
		if err != nil {
			return err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPut, strings.TrimRight(cfg.Endpoint, "/")+path, bytes.NewReader(payload))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/json")
		if user != "" {
			req.SetBasicAuth(user, password)
		}
		resp, err := client.Do(req)
		if err != nil {
			return fmt.Errorf("apply %s: %w", path, err)
		}
		defer resp.Body.Close()
		if resp.StatusCode/100 != 2 {
			return fmt.Errorf("apply %s: %s", path, resp.Status)
		}
		var result struct {
			Acknowledged bool `json:"acknowledged"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
			return fmt.Errorf("decode %s response: %w", path, err)
		}
		if !result.Acknowledged {
			return fmt.Errorf("Elasticsearch did not acknowledge %s", path)
		}
		return nil
	}
	for _, item := range []struct {
		stream  *stream
		mapping json.RawMessage
	}{{cfg.SFlow, sflowMapping}, {cfg.RDMA, rdmaMapping}} {
		s := item.stream
		if s == nil {
			continue
		}
		name := url.PathEscape(s.Index)
		if err := put("/_ilm/policy/"+name, s.policy()); err != nil {
			return err
		}
		if err := put("/_index_template/"+name, s.template(item.mapping, cfg.RefreshInterval)); err != nil {
			return err
		}
	}
	return nil
}

func (s stream) policy() map[string]any {
	return map[string]any{"policy": map[string]any{"phases": map[string]any{
		"hot": map[string]any{"actions": map[string]any{"rollover": map[string]string{
			"max_age": s.ILM.MaxAge, "max_primary_shard_size": s.ILM.MaxSize,
		}}},
		"delete": map[string]any{"min_age": s.ILM.DeleteAge, "actions": map[string]any{"delete": struct{}{}}},
	}}}
}

func (s stream) template(mapping json.RawMessage, interval string) map[string]any {
	return map[string]any{
		"index_patterns": []string{s.Index}, "data_stream": struct{}{}, "priority": 500,
		"template": map[string]any{
			"mappings": mapping,
			"settings": map[string]any{
				"index.number_of_shards": 1, "index.number_of_replicas": 0,
				"index.refresh_interval": interval, "index.codec": "best_compression",
				"index.lifecycle.name": s.Index,
			},
		},
	}
}
