package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

// Not parallel: the Google clients read their emulator endpoints from the environment.
func TestBuildRefusesProductionMarkerBeforeWritesAndRecordsTermination(t *testing.T) {
	for _, tc := range []struct {
		name, marker, buckets string
		reads                 int32
		termination           bool
	}{
		{"production marker", `{"role":"production"}`, `{"example-east":"east-test","example-west":"west-test"}`, 1, true},
		{"missing marker", ``, `{"example-east":"east-test","example-west":"west-test"}`, 1, true},
		{"production target", `{"role":"test"}`, `{"example-east":"east-production","example-west":"west-test"}`, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var reads, writes atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet {
					writes.Add(1)
					http.Error(w, "unexpected write", http.StatusForbidden)
					return
				}
				if strings.HasPrefix(r.URL.Path, "/computeMetadata/v1/") {
					w.Header().Set("Metadata-Flavor", "Google")
					switch r.URL.Path {
					case "/computeMetadata/v1/instance/attributes/cluster-name":
						io.WriteString(w, "example-worker")
					case "/computeMetadata/v1/instance/service-accounts/default/email":
						io.WriteString(w, "worker@example.iam.gserviceaccount.com")
					default:
						http.NotFound(w, r)
					}
					return
				}
				if !strings.HasSuffix(r.URL.Path, "/v1/bucket-role.json") || !strings.Contains(r.URL.Path, "/east-test/") {
					http.NotFound(w, r)
					return
				}
				reads.Add(1)
				if tc.marker == "" {
					http.NotFound(w, r)
					return
				}
				w.Header().Set("X-Goog-Generation", "7")
				io.WriteString(w, tc.marker)
			}))
			defer srv.Close()
			t.Setenv("GCE_METADATA_HOST", strings.TrimPrefix(srv.URL, "http://"))
			t.Setenv("STORAGE_EMULATOR_HOST", srv.URL)
			t.Setenv("POD_JOB_NAME", "marker-control")
			t.Setenv("POD_NAMESPACE", "example-builds")
			t.Setenv("POD_SERVICE_ACCOUNT", "example-builder")

			request := `{"repo":"github.com/example/input","attempt":1,"engine":{"hash":"` + strings.Repeat("1", 64) + `"},"sources":{"revision":1,"sources":[]},"test":true,"buckets":` + tc.buckets + `,"testBuckets":{"example-east":"east-test","example-west":"west-test"},"productionBuckets":{"example-east":"east-production","example-west":"west-production"}}`
			termination := filepath.Join(t.TempDir(), "termination-log")
			err := runBuildWithTerminationLog(t.Context(), []string{"list", "--request", request}, io.Discard, io.Discard, termination)
			if err == nil || reads.Load() != tc.reads || writes.Load() != 0 {
				t.Fatalf("guard reads=%d writes=%d error=%v", reads.Load(), writes.Load(), err)
			}
			if tc.termination {
				text, readErr := os.ReadFile(termination)
				if readErr != nil || strings.TrimSpace(string(text)) != strings.TrimSpace(err.Error()) || !strings.Contains(string(text), "east-test") || !strings.Contains(string(text), "v1/bucket-role.json") || !strings.Contains(string(text), "decision 33") {
					t.Fatalf("termination message = %q, %v, refusal error = %v", text, readErr, err)
				}
			}
		})
	}
}
