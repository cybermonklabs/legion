package main

import (
	"crypto/sha256"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/codegraphbases/testguard"
)

const (
	guardContractWest    = "example-bases-test"
	guardContractCentral = "example-bases-test-central"
	guardContractProd    = "example-bases-prod"
	guardContractProdAlt = "example-bases-prod-central"
	guardContractOther   = "example-bases-other"
	guardContractReached = "fixture operation reached storage"
)

func TestGuardedCommandsCheckBucketContract(t *testing.T) {
	const repo = "github.com/example/guard-fixture"
	const generation = "00000000-0000-4000-8000-000000000002"
	const testPair = "west=" + guardContractWest + ",central=" + guardContractCentral
	const prodPair = "west=" + guardContractProd + ",central=" + guardContractProdAlt
	const duplicateTest = "west=" + guardContractWest + ",central=" + guardContractWest
	const duplicateProd = "west=" + guardContractProd + ",central=" + guardContractProd

	fixture, engine := guardContractFixture(t, repo, generation)
	commands := []struct {
		name, operationPath string
		args                []string
	}{
		{name: "guard", args: []string{"guard"}},
		{name: "fetch", operationPath: "/v1/sources.json", args: []string{"fetch", "--repo", repo, "--engine", engine, "--generation", generation}},
		{name: "publish_list", operationPath: "/v1/sources.json", args: []string{"publish", "--list", filepath.Join(fixture, "sources.json")}},
		{name: "publish_sealed", operationPath: "/index.json", args: []string{"publish", "--engine-store", fixture, "--generation", generation, "--engine-row", filepath.Join(fixture, "engine-row.json")}},
		{name: "publish_withdraw", operationPath: "/o", args: []string{"publish", "--withdraw", generation}},
	}
	for _, tc := range []struct {
		name, target, test, production string
		badWestMarker                  bool
		westRole, wantError            string
	}{
		{name: "one_target_outside_test_set", target: "west=" + guardContractOther + ",central=" + guardContractCentral, test: testPair, production: prodPair, wantError: "outside the configured test pair"},
		{name: "one_overlap_across_regions", target: testPair, test: testPair, production: "west=" + guardContractProd + ",central=" + guardContractWest, wantError: "overlap"},
		{name: "one_marker_missing", target: testPair, test: testPair, production: prodPair, badWestMarker: true, wantError: "test role"},
		{name: "one_marker_is_production", target: testPair, test: testPair, production: prodPair, badWestMarker: true, westRole: "production", wantError: `has role "production"`},
		{name: "valid_pair", target: testPair, test: testPair, production: prodPair},
		{name: "duplicate_target_names", target: duplicateTest, test: testPair, production: prodPair, wantError: "distinct region=bucket"},
		{name: "duplicate_test_names", target: testPair, test: duplicateTest, production: prodPair, wantError: "distinct region=bucket"},
		{name: "duplicate_production_names", target: testPair, test: testPair, production: duplicateProd, wantError: "distinct region=bucket"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, command := range commands {
				t.Run(command.name, func(t *testing.T) {
					westRole := "test"
					if tc.badWestMarker {
						westRole = tc.westRole
					}
					fake := &guardContractStorage{
						roles: map[string]string{
							guardContractWest: westRole, guardContractCentral: "test", guardContractOther: "test",
						},
						markerReads:   make(map[string]int),
						operationPath: command.operationPath,
					}
					server := httptest.NewServer(http.HandlerFunc(fake.serve))
					t.Cleanup(server.Close)
					t.Setenv("STORAGE_EMULATOR_HOST", server.URL)
					t.Setenv("GCE_METADATA_HOST", server.Listener.Addr().String())

					args := append([]string{}, command.args...)
					args = append(args, "--test", "--buckets", tc.target, "--test-buckets", tc.test, "--production-buckets", tc.production)
					var store string
					if command.name == "fetch" {
						store = t.TempDir()
						args = append(args, "--store", store)
					}
					err := run(t.Context(), args, io.Discard, io.Discard)

					wantError := tc.wantError
					if tc.wantError == "" && command.operationPath != "" {
						wantError = guardContractReached
					}
					if wantError == "" {
						if err != nil {
							t.Errorf("guard rejected the valid pair: %v", err)
						}
					} else if err == nil || !strings.Contains(err.Error(), wantError) {
						t.Errorf("command error = %v, want %q", err, wantError)
					}

					fake.mu.Lock()
					defer fake.mu.Unlock()
					wantReads := make(map[string]int)
					switch {
					case tc.wantError == "":
						wantReads[guardContractWest], wantReads[guardContractCentral] = 1, 1
					case tc.badWestMarker:
						wantReads[guardContractWest] = 1
						if fake.markerReads[guardContractCentral] != 0 {
							wantReads[guardContractCentral] = 1
						}
					}
					if !maps.Equal(fake.markerReads, wantReads) {
						t.Errorf("marker reads by bucket = %v, want %v", fake.markerReads, wantReads)
					}
					wantOperation := tc.wantError == "" && command.operationPath != ""
					if (len(fake.nonMarkerCalls) != 0) != wantOperation || fake.writes != 0 || fake.callsBeforeMarkers != 0 {
						t.Errorf("non-marker calls = %v, writes = %d, calls before both markers = %d, want operation = %t with no writes or early calls",
							fake.nonMarkerCalls, fake.writes, fake.callsBeforeMarkers, wantOperation)
					}
					if store != "" && tc.wantError != "" {
						entries, err := os.ReadDir(store)
						if err != nil || len(entries) != 0 {
							t.Errorf("refused fetch left store entries %v, read error = %v", entries, err)
						}
					}
				})
			}
		})
	}
}

func TestGuardValidationRejectsDuplicateBucketNames(t *testing.T) {
	target := map[string]string{"west": guardContractWest}
	test := map[string]string{"west": guardContractWest, "central": guardContractCentral}
	production := map[string]string{"west": guardContractProd, "central": guardContractProdAlt}
	duplicateTest := map[string]string{"west": guardContractWest, "central": guardContractWest}
	duplicateProd := map[string]string{"west": guardContractProd, "central": guardContractProd}
	for _, tc := range []struct {
		name                     string
		target, test, production map[string]string
		wantError                bool
	}{
		{name: "valid_pair", target: test, test: test, production: production},
		{name: "valid_single_target", target: target, test: test, production: production},
		{name: "duplicate_target_names", target: duplicateTest, test: test, production: production, wantError: true},
		{name: "duplicate_test_names", target: target, test: duplicateTest, production: production, wantError: true},
		{name: "duplicate_production_names", target: target, test: test, production: duplicateProd, wantError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := testguard.ValidateTargets(tc.target, tc.test, tc.production)
			if (err != nil) != tc.wantError {
				t.Errorf("ValidateTargets(%v, %v, %v) = %v, want refusal = %t", tc.target, tc.test, tc.production, err, tc.wantError)
			}
		})
	}
}

func guardContractFixture(t *testing.T, repo, generation string) (string, string) {
	t.Helper()
	const engineJSON = `{"cli":"1.6.7","settings":{}}`
	engine := fmt.Sprintf("%x", sha256.Sum256([]byte(engineJSON)))
	root := t.TempDir()
	sealed := filepath.Join(root, repo, "bases", generation)
	if err := os.MkdirAll(sealed, 0700); err != nil {
		t.Fatal(err)
	}
	manifest := fmt.Sprintf(`{"repo":%q,"repositoryId":12345,"generation":%q,"parent":null,"commit":%q,"tree":%q,"engine":%s}`,
		repo, generation, strings.Repeat("a", 40), strings.Repeat("b", 40), engineJSON)
	for name, body := range map[string]string{
		filepath.Join(sealed, "manifest.json"): manifest,
		filepath.Join(sealed, "codegraph.db"):   "fixture database bytes",
		filepath.Join(root, "sources.json"):    `{"revision":1,"sources":[],"test":true}`,
		filepath.Join(root, "engine-row.json"): fmt.Sprintf(`{"hash":%q,"release":"v1.6.7","settings":{}}`, engine),
	} {
		if err := os.WriteFile(name, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	return root, engine
}

type guardContractStorage struct {
	mu                 sync.Mutex
	roles              map[string]string
	markerReads        map[string]int
	operationPath      string
	nonMarkerCalls     []string
	writes             int
	callsBeforeMarkers int
}

func (f *guardContractStorage) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()

	path, storagePath := strings.CutPrefix(r.URL.Path, "/storage/v1/b/")
	bucket, object, objectPath := strings.Cut(path, "/o")
	if r.Method == http.MethodGet && storagePath && objectPath && object == "/v1/bucket-role.json" {
		f.markerReads[bucket]++
		w.Header().Set("Content-Type", "application/json")
		if role := f.roles[bucket]; role != "" {
			w.Header().Set("X-Goog-Generation", "1")
			_, _ = fmt.Fprintf(w, `{"role":%q}`, role)
		} else {
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"error":{"code":404,"message":"fixture marker missing"}}`)
		}
		return
	}

	f.nonMarkerCalls = append(f.nonMarkerCalls, r.Method+" "+r.URL.Path)
	if f.markerReads[guardContractWest] == 0 || f.markerReads[guardContractCentral] == 0 {
		f.callsBeforeMarkers++
	}
	switch r.Method {
	case http.MethodDelete, http.MethodPatch, http.MethodPost, http.MethodPut:
		f.writes++
	}
	if r.Method == http.MethodGet && r.URL.Path == "/computeMetadata/v1/instance/zone" {
		w.Header().Set("Metadata-Flavor", "Google")
		_, _ = io.WriteString(w, "projects/1/zones/central-a")
		return
	}
	if r.Method == http.MethodGet && storagePath && objectPath && f.operationPath != "" &&
		(bucket == guardContractWest || bucket == guardContractCentral) && strings.HasSuffix(r.URL.Path, f.operationPath) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = fmt.Fprintf(w, `{"error":{"code":403,"message":%q}}`, guardContractReached)
		return
	}
	http.Error(w, "unexpected fixture request", http.StatusBadRequest)
}
