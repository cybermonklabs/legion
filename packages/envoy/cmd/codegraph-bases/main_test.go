package main

import (
	"bytes"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestTestCommandsRefuseProductionBeforeOperating(t *testing.T) {
	const testPair = "west=example-bases-test,central=example-bases-test-central"
	const prodPair = "west=example-bases-prod,central=example-bases-prod-central"
	const generation = "00000000-0000-4000-8000-000000000001"
	commands := [][]string{
		{"guard", "--test"},
		{"publish", "--test", "--list", "source-list.json"},
		{"publish", "--test", "--engine-store", "/example", "--generation", generation, "--engine-row", "engine-row.json"},
		{"publish", "--test", "--withdraw", generation},
		{"fetch", "--test", "--repo", "github.com/example/widget", "--engine", strings.Repeat("a", 64), "--generation", generation, "--store", t.TempDir()},
	}
	for _, tc := range []struct {
		name, target, test, prod string
		marker                   string
		readCount                int32
		want                     string
	}{
		{"production not configured as test", prodPair, testPair, prodPair, "test", 0, "outside the configured test pair"},
		{"overlapping pairs", testPair, testPair, testPair, "test", 0, "overlap"},
		{"misconfigured production target", prodPair, prodPair, testPair, "production", 1, `has role "production"`},
		{"missing role marker", testPair, testPair, prodPair, "", 1, "test role"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var reads, operations atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || !strings.HasSuffix(r.URL.Path, "/v1/bucket-role.json") {
					operations.Add(1)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				reads.Add(1)
				w.Header().Set("Content-Type", "application/json")
				if tc.marker == "" {
					w.WriteHeader(http.StatusNotFound)
					_, _ = io.WriteString(w, `{"error":{"message":"not found","code":404}}`)
					return
				}
				_, _ = io.WriteString(w, `{"role":"`+tc.marker+`"}`)
			}))
			defer server.Close()
			t.Setenv("STORAGE_EMULATOR_HOST", server.URL)
			for _, command := range commands {
				args := append(command[:len(command):len(command)], "--buckets", tc.target, "--test-buckets", tc.test, "--production-buckets", tc.prod)
				if err := run(t.Context(), args, io.Discard, io.Discard); err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Errorf("%v returned %v, expected %q", command, err, tc.want)
				}
			}
			if got, expected := reads.Load(), tc.readCount*int32(len(commands)); got != expected || operations.Load() != 0 {
				t.Fatalf("got %d marker reads and %d other calls, wanted %d marker reads only", got, operations.Load(), expected)
			}
		})
	}
}

func TestEngineRowOnlyAllowedForTestSeeds(t *testing.T) {
	const generation = "00000000-0000-4000-8000-000000000001"
	var operations atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		operations.Add(1)
		w.WriteHeader(http.StatusBadRequest)
	}))
	t.Cleanup(server.Close)
	t.Setenv("STORAGE_EMULATOR_HOST", server.URL)
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--engine-store", "/example", "--generation", generation}, "--test is required"},
		{[]string{"--test", "--list", "sources.json"}, "choose one of"},
		{[]string{"--test", "--withdraw", generation}, "choose one of"},
	} {
		command := append([]string{"publish", "--engine-row", "engine-row.json"}, tc.args...)
		if err := run(t.Context(), command, io.Discard, io.Discard); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%v returned %v, expected %q", command, err, tc.want)
		}
	}
	if got := operations.Load(); got != 0 {
		t.Fatalf("refused commands made %d Storage requests", got)
	}
}

func TestGuardChecksBothTestMarkers(t *testing.T) {
	var reads atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || !strings.HasSuffix(r.URL.Path, "/v1/bucket-role.json") {
			t.Errorf("unexpected method/path %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		reads.Add(1)
		_, _ = io.WriteString(w, `{"role":"test"}`)
	}))
	defer server.Close()
	t.Setenv("STORAGE_EMULATOR_HOST", server.URL)
	buckets := []string{"--buckets", "w=example-bases-test,c=example-bases-test-central", "--test-buckets", "w=example-bases-test,c=example-bases-test-central", "--production-buckets", "w=example-bases-prod,c=example-bases-prod-central"}
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"explicit test flag", []string{"guard", "--test"}},
		{"plain guard", []string{"guard"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := reads.Load()
			err := run(t.Context(), append(tc.args, buckets...), io.Discard, io.Discard)
			if got := reads.Load() - before; err != nil || got != 2 {
				t.Fatalf("test pair guard: %v (%d marker reads)", err, got)
			}
		})
	}
}

func TestSourcesPrintBindsTheConfiguredPair(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || !strings.HasSuffix(r.URL.Path, "/v1/sources.json") {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		requests.Add(1)
		w.Header().Set("X-Goog-Generation", "1")
		_, _ = io.WriteString(w, `{"revision":15,"sources":[{"repo":"github.com/example/widget","repositoryId":123456789,"defaultBranch":"main"}]}`)
	}))
	t.Cleanup(server.Close)
	t.Setenv("STORAGE_EMULATOR_HOST", server.URL)
	var output bytes.Buffer
	args := []string{"sources", "--print", "--buckets", "west=example-bases-test,central=example-bases-test-central"}
	if err := run(t.Context(), args, &output, io.Discard); err != nil {
		t.Fatal(err)
	}
	var result struct {
		Revision int64             `json:"revision"`
		Buckets  map[string]string `json:"buckets"`
	}
	if err := json.Unmarshal(output.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"west": "example-bases-test", "central": "example-bases-test-central"}
	if got := requests.Load(); got < 1 || result.Revision != 15 || !maps.Equal(result.Buckets, want) {
		t.Fatalf("sources --print returned %s after %d storage reads, want revision 15 for %v", &output, got, want)
	}
}
