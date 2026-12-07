package main

//ci:reads packages/daemon/internal/sim/raw/testdata/raw/r2-complete/** TestLegionSimCollectUsesProxyWithoutReadingATokenFile serves the existing complete fixture's Dispatch events to the real CLI

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/raw"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
)

func TestLegionSimCollectUsesProxyWithoutReadingATokenFile(t *testing.T) {
	binary := buildLegionSim(t)
	fixture := filepath.Join("..", "..", "internal", "sim", "raw", "testdata", "raw", "r2-complete")
	manifestBytes, err := os.ReadFile(filepath.Join(fixture, raw.RawManifestFile))
	if err != nil {
		t.Fatal(err)
	}
	var manifest raw.RawManifest
	if err := json.Unmarshal(manifestBytes, &manifest); err != nil {
		t.Fatal(err)
	}
	events := map[string][]json.RawMessage{}
	details := map[string]map[string]any{}
	for file := range manifest.Files {
		if !strings.HasPrefix(file, "events/") || !strings.HasSuffix(file, ".jsonl") {
			continue
		}
		key := strings.TrimSuffix(strings.TrimPrefix(file, "events/"), ".jsonl")
		body, err := os.ReadFile(filepath.Join(fixture, filepath.FromSlash(file)))
		if err != nil {
			t.Fatal(err)
		}
		decoder := json.NewDecoder(bytes.NewReader(body))
		detail := map[string]any{"key": key, "project": manifest.Project, "closed_at": nil}
		for {
			var message json.RawMessage
			if err := decoder.Decode(&message); err == io.EOF {
				break
			} else if err != nil {
				t.Fatal(err)
			}
			events[key] = append(events[key], message)
			var event struct {
				Seq     int64          `json:"seq"`
				Type    string         `json:"type"`
				At      string         `json:"created_at"`
				Payload map[string]any `json:"payload"`
			}
			if err := json.Unmarshal(message, &event); err != nil {
				t.Fatal(err)
			}
			if event.Type == "issue.created" {
				detail["created_at"] = event.At
			}
			if event.Type == "issue.created" || event.Type == "issue.updated" || event.Type == "issue.closed" {
				for name, value := range event.Payload {
					detail[name] = value
				}
				detail["updated_at"] = event.At
			}
			if event.Type == "issue.closed" {
				detail["closed_at"] = event.At
			}
			detail["last_seq"] = event.Seq
		}
		details[key] = detail
	}
	if len(events["ACME-1"]) == 0 {
		t.Fatal("the complete fixture has no expected Dispatch-derived record")
	}
	keys := make([]string, 0, len(details))
	for key := range details {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	listed := make([]map[string]any, 0, len(keys))
	for _, key := range keys {
		listed = append(listed, details[key])
	}
	var directRequests, proxyRequests atomic.Int64
	direct := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		directRequests.Add(1)
		http.Error(w, "direct Dispatch fallback is forbidden", http.StatusForbidden)
	}))
	t.Cleanup(direct.Close)
	socket := testtmp.Socket(t, "dispatch.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxyRequests.Add(1)
		if r.Method != http.MethodGet || r.Header.Get("Authorization") != "" || r.Header.Get("DPoP") != "" || r.URL.IsAbs() || !strings.HasPrefix(r.RequestURI, "/api/") {
			t.Errorf("invalid credential-free proxy request: method=%s target=%s auth-present=%t proof-present=%t", r.Method, r.RequestURI, r.Header.Get("Authorization") != "", r.Header.Get("DPoP") != "")
			http.Error(w, "invalid proxy request", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/api/v1/events/log":
			fmt.Fprint(w, `[]`)
		case r.URL.Path == "/api/v1/issues":
			rows := listed
			if r.URL.Query().Get("offset") != "0" {
				rows = []map[string]any{}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"issues": rows, "limit": 250, "offset": 0, "total": len(listed)})
		case strings.HasPrefix(r.URL.Path, "/api/v1/issues/") && strings.HasSuffix(r.URL.Path, "/events"):
			key := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/v1/issues/"), "/events")
			if rows, held := events[key]; held {
				_ = json.NewEncoder(w).Encode(rows)
			} else {
				http.NotFound(w, r)
			}
		case strings.HasPrefix(r.URL.Path, "/api/v1/issues/"):
			key := strings.TrimPrefix(r.URL.Path, "/api/v1/issues/")
			if detail, held := details[key]; held {
				_ = json.NewEncoder(w).Encode(detail)
			} else {
				http.NotFound(w, r)
			}
		default:
			t.Errorf("unexpected proxy request %s", r.RequestURI)
			http.NotFound(w, r)
		}
	})}
	t.Cleanup(func() { _ = server.Close() })
	go func() { _ = server.Serve(listener) }()
	t.Setenv("DISPATCH_PROXY_SOCKET", socket)
	// The collection refuses a token file named beside the proxy's socket, so none is named.
	t.Setenv("DISPATCH_TOKEN_FILE", "")
	t.Setenv("LEGION_SIM_TEST_GITHUB_TOKEN", "github-token-of-the-test")
	t.Setenv("HTTP_PROXY", direct.URL)
	t.Setenv("HTTPS_PROXY", direct.URL)
	arguments := func(out string) []string {
		args := []string{"collect", "--project", manifest.Project, "--from", "2001-03-05T10:00:00Z", "--to", "2001-03-05T13:00:00Z", "--before", "1h", "--after", "30m", "--tick-interval", "5m", "--collector", "proxy-fixture", "--dispatch-url", direct.URL + "/prefix-the-proxy-adds", "--github-api", direct.URL, "--github-token-env", "LEGION_SIM_TEST_GITHUB_TOKEN", "--skip-repository", "acme/repo-1", "--skip-repository", "acme/repo-2", "--log", filepath.Join(fixture, "log.jsonl"), "--out", out}
		for _, part := range manifest.Parts {
			args = append(args, "--part", fmt.Sprintf("%s,%s,%s,%s", part.Start.Format(time.RFC3339Nano), part.Release, part.Commit, part.Rule))
		}
		return args
	}
	out := filepath.Join(t.TempDir(), "raw")
	printed, code := runLegionSimFailing(t, binary, arguments(out)...)
	if code != 0 {
		t.Fatalf("proxy collection exited %d:\n%s", code, printed)
	}
	if proxyRequests.Load() == 0 || directRequests.Load() != 0 {
		t.Fatalf("proxy requests=%d direct requests=%d", proxyRequests.Load(), directRequests.Load())
	}
	actualBytes, err := os.ReadFile(filepath.Join(out, "events", "ACME-1.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var actual []json.RawMessage
	decoder := json.NewDecoder(bytes.NewReader(actualBytes))
	for {
		var row json.RawMessage
		if err := decoder.Decode(&row); err == io.EOF {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		actual = append(actual, row)
	}
	canonical := func(rows []json.RawMessage) []any {
		values := make([]any, 0, len(rows))
		for _, row := range rows {
			var value any
			if err := json.Unmarshal(row, &value); err != nil {
				t.Fatal(err)
			}
			values = append(values, value)
		}
		return values
	}
	if !reflect.DeepEqual(canonical(actual), canonical(events["ACME-1"])) {
		t.Fatal("the real collection entrypoint lost the fixture's expected Dispatch-derived records")
	}
	unavailable := filepath.Join(filepath.Dir(socket), "unavailable.sock")
	t.Setenv("DISPATCH_PROXY_SOCKET", unavailable)
	printed, code = runLegionSimFailing(t, binary, arguments(filepath.Join(t.TempDir(), "unavailable"))...)
	if code == 0 || !strings.Contains(printed, "unavailable.sock") || strings.Contains(printed, "read the Dispatch token") || directRequests.Load() != 0 {
		t.Fatalf("configured socket boundary was bypassed: exit=%d direct=%d\n%s", code, directRequests.Load(), printed)
	}
}
