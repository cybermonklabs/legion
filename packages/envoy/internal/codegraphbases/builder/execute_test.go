package builder

import (
	"encoding/json"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/codegraphbases"
	"github.com/sjawhar/envoy/internal/codegraphbases/jobspec"
)

// Not parallel: the Cloud Storage and metadata clients read emulator endpoints from the process environment.
func TestExecuteListPublishesAndRecordsTenantRun(t *testing.T) {
	for _, name := range []string{"remove last source", "unreadable production marker", "missing pod UID", "undersized device"} {
		t.Run(name, func(t *testing.T) {
			fake, _ := newPublicationStore(t)
			fake.put(publicationWest, "v1/bucket-role.json", []byte(`{"role":"production"}`), fake.now())
			if name != "unreadable production marker" {
				fake.put(publicationCentral, "v1/bucket-role.json", []byte(`{"role":"production"}`), fake.now())
			}
			var centralMutations atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if !strings.HasPrefix(r.URL.Path, "/computeMetadata/v1/") {
					storagePath := strings.TrimPrefix(r.URL.EscapedPath(), "/upload")
					if r.Method != http.MethodGet && strings.HasPrefix(storagePath, "/storage/v1/b/"+publicationCentral+"/") {
						centralMutations.Add(1)
					}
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
				Run: fixtureListRun, Attempt: 1,
				Sources: codegraphbases.Sources{Revision: 2, Sources: []codegraphbases.Source{}},
				Buckets: production, ProductionBuckets: production,
				TestBuckets: codegraphbases.BucketPair{"example-west": "example-test-west", "example-central": "example-test-central"},
			}
			if name == "remove last source" {
				for _, bucket := range production {
					fake.putJSON(bucket, "v1/sources.json", codegraphbases.Sources{
						Revision: 1,
						Sources:  []codegraphbases.Source{{Repo: publicationRepo, RepositoryID: publicationRepositoryID, DefaultBranch: "main"}},
					}, fake.now())
				}
			}
			if name == "undersized device" {
				req.RequiredDiskBytes = math.MaxInt64
			}
			err := Execute(t.Context(), jobspec.List, req, io.Discard)
			prefix := "runs/v1/list/" + fixtureListRun + "/example-production-list/" + fixturePodUID
			if name == "remove last source" {
				if err != nil {
					t.Fatalf("Execute tenant-wide empty list: %v", err)
				}
				if centralMutations.Load() == 0 {
					t.Fatal("the mutation probe missed the verified central bucket's writes")
				}
				for _, bucket := range production {
					got, present := fake.object(bucket, "v1/sources.json")
					var sources codegraphbases.Sources
					if !present || json.Unmarshal(got.body, &sources) != nil ||
						sources.Revision != 2 || sources.Sources == nil || len(sources.Sources) != 0 {
						t.Errorf("%s last source was not removed at revision 2: %s", bucket, got.body)
					}
				}
				finished, present := fake.object(publicationCentral, prefix+".json")
				var receipt codegraphbases.ListRunResult
				if !present || json.Unmarshal(finished.body, &receipt) != nil || receipt.Run != fixtureListRun || receipt.ListRevision != 2 ||
					receipt.Job != "example-production-list" || receipt.Attempt != 1 || receipt.PodUID != fixturePodUID ||
					receipt.Buckets["example-central"].Result != "ok" || receipt.Buckets["example-west"].Result != "ok" {
					t.Fatalf("tenant-wide terminal receipt = %s", finished.body)
				}
				var wireReceipt any
				if err := json.Unmarshal(finished.body, &wireReceipt); err != nil {
					t.Fatal(err)
				}
				if err := receiptSchema(t, "list-run-result.schema.json").Validate(wireReceipt); err != nil {
					t.Fatalf("terminal list receipt disagrees with its published schema: %v", err)
				}
				phase, present := fake.object(publicationCentral, prefix+".phase-1.json")
				var observed listPhaseReceipt
				if !present || json.Unmarshal(phase.body, &observed) != nil || observed.Run != fixtureListRun ||
					observed.Attempt != 1 || observed.ListRevision != 2 || observed.PodUID != fixturePodUID ||
					observed.Sequence != 1 || observed.Event != "start" {
					t.Fatalf("tenant-wide list start receipt = %s", phase.body)
				}
				for _, body := range [][]byte{finished.body, phase.body} {
					var record map[string]json.RawMessage
					if err := json.Unmarshal(body, &record); err != nil {
						t.Fatal(err)
					}
					for _, field := range []string{"repo", "repositoryId", "engine", "engineHash", "generation", "parent"} {
						if _, present := record[field]; present {
							t.Errorf("tenant-wide receipt includes %s: %s", field, body)
						}
					}
				}
				return
			}
			if count := centralMutations.Load(); name == "unreadable production marker" && count != 0 {
				t.Fatalf("attempted %d mutations in the unverified central bucket", count)
			}
			_, healthy := fake.object(publicationWest, "v1/sources.json")
			_, other := fake.object(publicationCentral, "v1/sources.json")
			if err == nil || other || healthy != (name == "unreadable production marker") {
				t.Fatalf("Execute returned %v, source-list writes west=%t central=%t", err, healthy, other)
			}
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
				var result codegraphbases.ListRunResult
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

func TestListWriterRefusesBaseIdentity(t *testing.T) {
	for name, addBase := range map[string]func(*codegraphbases.RunResult){
		"generation": func(result *codegraphbases.RunResult) { result.Generation = fixtureGeneration },
		"parent": func(result *codegraphbases.RunResult) {
			result.Parent = &codegraphbases.RunParent{Generation: fixtureGeneration, Bucket: publicationWest}
		},
	} {
		t.Run(name, func(t *testing.T) {
			fake, store := newPublicationStore(t)
			result := codegraphbases.RunResult{
				Job: "example-production-list", Attempt: 1, PodUID: fixturePodUID, Cluster: "example-west",
				KubernetesServiceAccount: "builds/example-builder", GoogleAccount: "builder@example.invalid",
				Buckets: map[string]codegraphbases.BucketResult{"example-west": {Result: "ok"}, "example-central": {Result: "ok"}},
				Phases:  []codegraphbases.RunPhase{},
			}
			withBase := result
			addBase(&withBase)
			key := "runs/v1/list/" + fixtureListRun + "/" + result.Job + "/" + result.PodUID + ".json"
			if err := store.WriteListRunResult(t.Context(), publicationWest, fixtureListRun, 2, withBase); err == nil {
				t.Fatalf("the list writer accepted a base %s", name)
			}
			if _, present := fake.object(publicationWest, key); present {
				t.Fatalf("the list writer stored a receipt with a base %s", name)
			}
			if err := store.WriteListRunResult(t.Context(), publicationWest, fixtureListRun, 2, result); err != nil {
				t.Fatalf("the same list receipt without a base identity: %v", err)
			}
			if _, present := fake.object(publicationWest, key); !present {
				t.Fatal("the valid list result did not write its exact Pod key")
			}
		})
	}
}

func TestRepositoryMaintenanceRefusesReservedHostsBeforeStorage(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		http.Error(w, "unexpected storage or metadata request", http.StatusBadRequest)
	}))
	defer server.Close()
	t.Setenv("STORAGE_EMULATOR_HOST", server.URL)
	t.Setenv("GCE_METADATA_HOST", strings.TrimPrefix(server.URL, "http://"))
	for _, kind := range []jobspec.Kind{jobspec.Withdraw, jobspec.BucketGC, jobspec.Retire} {
		t.Run(string(kind), func(t *testing.T) {
			if err := sourceBuildRequest().Validate(kind); err != nil {
				t.Fatalf("the ordinary GitHub request did not qualify: %v", err)
			}
			for _, host := range []string{"list", "grant-probe"} {
				t.Run(host, func(t *testing.T) {
					req := sourceBuildRequest()
					req.Repo = host + "/example/source"
					before := requests.Load()
					err := Execute(t.Context(), kind, req, io.Discard)
					want := `reserved repository host "` + host + `"`
					if err == nil || !strings.Contains(err.Error(), want) || requests.Load() != before {
						t.Fatalf("Execute returned %v after %d requests, want %q before contacting storage",
							err, requests.Load()-before, want)
					}
				})
			}
		})
	}
}
