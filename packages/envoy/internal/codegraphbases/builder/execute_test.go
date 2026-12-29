package builder

import (
	"encoding/json"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/codegraphbases"
	"github.com/sjawhar/envoy/internal/codegraphbases/jobspec"
)

// Not parallel: the Cloud Storage and metadata clients read emulator endpoints from the process environment.
func TestExecuteKeepsVerifiedProductionRegionAndRefusesInvalidAdmission(t *testing.T) {
	for _, name := range []string{"unreadable production marker", "missing pod UID", "undersized device"} {
		t.Run(name, func(t *testing.T) {
			fake, _ := newPublicationStore(t)
			fake.put(publicationWest, "v1/bucket-role.json", []byte(`{"role":"production"}`), fake.now())
			if name != "unreadable production marker" {
				fake.put(publicationCentral, "v1/bucket-role.json", []byte(`{"role":"production"}`), fake.now())
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if !strings.HasPrefix(r.URL.Path, "/computeMetadata/v1/") {
					fake.serve(w, r)
					return
				}
				w.Header().Set("Metadata-Flavor", "Google")
				switch strings.TrimPrefix(r.URL.Path, "/computeMetadata/v1/") {
				case "instance/attributes/cluster-name":
					_, _ = io.WriteString(w, "example-central")
				case "instance/zone":
					_, _ = io.WriteString(w, "projects/123/zones/example-central-b")
				case "instance/service-accounts/default/email":
					_, _ = io.WriteString(w, "builder@example.invalid")
				default:
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			t.Setenv("GCE_METADATA_HOST", strings.TrimPrefix(server.URL, "http://"))
			t.Setenv("STORAGE_EMULATOR_HOST", server.URL)
			t.Setenv("POD_JOB_NAME", "example-production-list")
			t.Setenv("POD_NAMESPACE", "builds")
			t.Setenv("POD_SERVICE_ACCOUNT", "example-builder")
			pod := fixturePodUID
			if name == "missing pod UID" {
				pod = ""
			}
			t.Setenv("POD_UID", pod)
			production := codegraphbases.BucketPair{"example-west": publicationWest, "example-central": publicationCentral}
			req := Request{
				Repo: publicationRepo, RepositoryID: publicationRepositoryID, Attempt: 1, Engine: publicationEngine(),
				Sources: codegraphbases.Sources{Revision: 1, Sources: []codegraphbases.Source{{Repo: publicationRepo, RepositoryID: publicationRepositoryID, DefaultBranch: "main"}}},
				Buckets: production, ProductionBuckets: production,
				TestBuckets: codegraphbases.BucketPair{"example-west": "example-test-west", "example-central": "example-test-central"},
			}
			if name == "undersized device" {
				req.RequiredDiskBytes = math.MaxInt64
			}
			err := Execute(t.Context(), jobspec.List, req, io.Discard)
			_, healthy := fake.object(publicationWest, "v1/sources.json")
			_, other := fake.object(publicationCentral, "v1/sources.json")
			if err == nil || other || healthy != (name == "unreadable production marker") {
				t.Fatalf("Execute returned %v, source-list writes west=%t central=%t", err, healthy, other)
			}
			prefix := publicationRunPrefix + req.Engine.Hash + "/example-production-list/" + fixturePodUID
			switch name {
			case "missing pod UID":
				if !strings.Contains(err.Error(), "POD_UID") {
					t.Fatalf("missing Pod UID error = %v", err)
				}
			case "undersized device":
				if !strings.Contains(err.Error(), "disk-low:") {
					t.Fatalf("undersized-device error = %v", err)
				}
				if _, present := fake.object(publicationCentral, prefix+".phase-2.json"); !present {
					t.Fatal("disk refusal lacked its phase completion receipt")
				}
			case "unreadable production marker":
				finished, present := fake.object(publicationWest, prefix+".json")
				var result codegraphbases.RunResult
				if !present || json.Unmarshal(finished.body, &result) != nil ||
					result.Buckets["example-west"].Result != "ok" || result.Buckets["example-central"].Result != "upload" {
					t.Fatalf("verified region did not retain its result: %s", finished.body)
				}
				if _, present := fake.object(publicationCentral, prefix+".json"); present {
					t.Fatal("wrote a terminal receipt in the unverified region")
				}
			}
		})
	}
}
