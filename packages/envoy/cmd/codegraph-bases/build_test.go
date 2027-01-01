package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/codegraphbases/jobspec"
)

// Not parallel: the Google clients read their emulator endpoints from the environment. The
// termination message is the Job's error, which, like a run reason, holds no storage client text
// (ruling 145).
func TestBuildRefusesProductionMarkerBeforeWritesAndRecordsTermination(t *testing.T) {
	for _, tc := range []struct {
		name, marker, buckets string
		reads                 int32
		termination           bool
	}{
		{"production marker", `{"role":"production"}`, `{"example-east":"east-test","example-west":"west-test"}`, 1, true},
		{"missing marker", ``, `{"example-east":"east-test","example-west":"west-test"}`, 1, true},
		{"production target", `{"role":"test"}`, `{"example-east":"east-production","example-west":"west-test"}`, 0, false},
		{"duplicate test target", `{"role":"test"}`, `{"example-east":"east-test","example-west":"east-test"}`, 0, false},
		{"swapped test targets", `{"role":"test"}`, `{"example-east":"west-test","example-west":"east-test"}`, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var reads, writes, identityReads atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet {
					writes.Add(1)
					http.Error(w, "unexpected write", http.StatusForbidden)
					return
				}
				if strings.HasPrefix(r.URL.Path, "/computeMetadata/v1/") {
					identityReads.Add(1)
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

			request := `{"run":"00000000-0000-4000-8000-000000000031","attempt":1,"sources":{"revision":1,"sources":[]},"test":true,"buckets":` + tc.buckets + `,"testBuckets":{"example-east":"east-test","example-west":"west-test"},"productionBuckets":{"example-east":"east-production","example-west":"west-production"}}`
			termination := filepath.Join(t.TempDir(), "termination-log")
			err := runBuildWithTerminationLog(t.Context(), []string{"list", "--request", request}, io.Discard, io.Discard, termination)
			if err == nil || reads.Load() != tc.reads || writes.Load() != 0 || identityReads.Load() != 0 {
				t.Fatalf("guard reads=%d writes=%d identity reads=%d error=%v", reads.Load(), writes.Load(), identityReads.Load(), err)
			}
			if tc.termination {
				text, readErr := os.ReadFile(termination)
				if readErr != nil || strings.TrimSpace(string(text)) != strings.TrimSpace(err.Error()) || !strings.Contains(string(text), "east-test") || !strings.Contains(string(text), "v1/bucket-role.json") || !strings.Contains(string(text), "decision 33") {
					t.Fatalf("termination message = %q, %v, refusal error = %v", text, readErr, err)
				}
				if strings.Contains(string(text), "googleapi") {
					t.Errorf("termination message %q holds the storage client's text", text)
				}
			}
		})
	}
}

func TestBuildBucketFlagsReachTheBuilderAndCannotOverrideAnExplicitPair(t *testing.T) {
	t.Parallel()
	req := `{"run":"00000000-0000-4000-8000-000000000031","attempt":1,"sources":{"revision":1,"sources":[]},"test":true,"buckets":{"west":"fixture-west","central":"fixture-central"}}`
	args := []string{
		"render", "--kind", "list", "--request", req, "--job-name", "example-list",
		"--namespace", "builds", "--image", "example.test/builder@sha256:" + strings.Repeat("0", 64),
		"--disk-profile", writeDiskProfile(t, "list", "fixture-spot"),
		"--service-account", "example-builder", "--chain", "fixture", "--spot-class", "fixture-spot",
		"--test-buckets", "west=fixture-west,central=fixture-central",
		"--production-buckets", "west=fixture-west-prod,central=fixture-central-prod",
	}
	var manifest, stderr bytes.Buffer
	if err := run(t.Context(), append([]string{"build"}, args...), &manifest, &stderr); err != nil {
		t.Fatalf("render with explicit buckets: %v (%s)", err, &stderr)
	}
	var job struct {
		Spec struct {
			Template struct {
				Spec struct {
					Containers []struct{ Args []string }
				}
			}
		}
	}
	if err := json.Unmarshal(manifest.Bytes(), &job); err != nil {
		t.Fatal(err)
	}
	if len(job.Spec.Template.Spec.Containers) != 1 {
		t.Fatalf("job has %d containers", len(job.Spec.Template.Spec.Containers))
	}
	argv := job.Spec.Template.Spec.Containers[0].Args
	want := "--test-buckets central=fixture-central,west=fixture-west --production-buckets central=fixture-central-prod,west=fixture-west-prod --required-disk-bytes=1073741824"
	if len(argv) != 9 || strings.Join(argv[4:], " ") != want {
		t.Fatalf("rendered builder args = %q", argv)
	}
	var renderedRequest map[string]json.RawMessage
	if err := json.Unmarshal([]byte(argv[3]), &renderedRequest); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"repo", "repositoryId", "engine"} {
		if _, present := renderedRequest[field]; present {
			t.Errorf("rendered list request includes %s: %s", field, argv[3])
		}
	}
	for _, field := range []string{`"repo":null`, `"repositoryId":0`, `"engine":{}`} {
		payload := req[:len(req)-1] + "," + field + "}"
		renderArgs := append([]string(nil), args...)
		renderArgs[4] = payload
		manifest.Reset()
		if err := run(t.Context(), append([]string{"build"}, renderArgs...), &manifest, &stderr); err == nil ||
			!strings.Contains(err.Error(), "requires no repository or engine") || manifest.Len() != 0 {
			t.Fatalf("render did not refuse %s before applying the bucket flags: %v", field, err)
		}
		if err := run(t.Context(), []string{"build", "list", "--request", payload}, io.Discard, &stderr); err == nil ||
			!strings.Contains(err.Error(), "requires no repository or engine") {
			t.Fatalf("runtime did not refuse %s before starting storage: %v", field, err)
		}
	}
	argv[5] = "central=fixture-central,west=unexpected-fixture"
	err := runBuild(t.Context(), argv[1:], io.Discard, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "--test-buckets disagrees") {
		t.Fatalf("runtime did not reject changed flags before client creation: %v", err)
	}
}

func TestRenderFetchProbePinsWorkerWithNativeSpotPlacement(t *testing.T) {
	t.Parallel()
	request := `{"repo":"github.com/example/input","repositoryId":1234,"attempt":1,"engine":{"hash":"` + strings.Repeat("1", 64) +
		`"},"commit":"` + strings.Repeat("2", 40) + `","brokerURL":"https://broker.example.test","test":true,
		"sources":{"revision":1,"sources":[{"repo":"github.com/example/input","repositoryId":1234,"defaultBranch":"main"}]},
		"buckets":{"west":"west-test","central":"central-test"},
		"testBuckets":{"west":"west-test","central":"central-test"},
		"productionBuckets":{"west":"west-prod","central":"central-prod"}}`
	const spotClass = "fixture-spot-class"
	for _, workerFlag := range []string{"--worker", "--worker-cluster"} {
		t.Run(workerFlag, func(t *testing.T) {
			args := []string{
				"render", "--kind", "fetch-probe", "--request", request, "--job-name", "example-probe",
				"--namespace", "builds", "--image", "example.test/builder@sha256:" + strings.Repeat("0", 64),
				"--disk-profile", writeDiskProfile(t, "fetch-probe", spotClass), "--spot-class", spotClass,
				"--service-account", "example-builder", "--chain", "fixture", workerFlag, "central-worker",
			}
			var manifest, stderr bytes.Buffer
			if err := run(t.Context(), append([]string{"build"}, args...), &manifest, &stderr); err != nil {
				t.Fatalf("render pinned fetch probe: %v (%s)", err, &stderr)
			}
			var job struct {
				Spec struct {
					Template struct {
						Metadata struct{ Annotations map[string]string }
						Spec     struct {
							NodeSelector     map[string]string
							RuntimeClassName *string
						}
					}
				}
			}
			if err := json.Unmarshal(manifest.Bytes(), &job); err != nil {
				t.Fatal(err)
			}
			pod := job.Spec.Template
			if pod.Metadata.Annotations["theorem.dev/cluster"] != "central-worker" ||
				pod.Spec.NodeSelector["cloud.google.com/compute-class"] != spotClass ||
				pod.Spec.RuntimeClassName != nil {
				t.Fatalf("wrong placement for %s: %#v", workerFlag, pod)
			}
		})
	}
}

func writeDiskProfile(t *testing.T, mode, class string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "build-disk-profile.json")
	profile := jobspec.DiskProfile{
		Version: 1, Mode: jobspec.Kind(mode), ComputeClass: class,
		RequestBytes: 2147483648, LimitBytes: 3221225472, RequiredBytes: 1073741824, AvailableBytes: 4294967296,
	}
	if mode != string(jobspec.List) {
		profile.RepositoryID, profile.EngineHash = 1234, strings.Repeat("1", 64)
	}
	body, err := json.Marshal(profile)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, body, 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

// Ruling 213 item 6: on the direct route the scoped broker runs `build resolve-source <id>`
// before the Job knows its target commit, so the command takes the repository ID alone, as well
// as the ID and a commit. With one argument it reaches the Airlock lookup, which here refuses the
// missing placeholder and writes that reason; with no argument or three it refuses its arity
// and writes nothing.
//
// Not parallel: the lookup reads its broker variable from the process environment.
func TestResolveSourceCommandTakesTheRepositoryIDAlone(t *testing.T) {
	t.Setenv("GITHUB_CODEGRAPH_BASES_READ", "")
	for _, args := range [][]string{{"1800000202"}, {"1800000202", strings.Repeat("3", 40)}} {
		var out bytes.Buffer
		err := runBuild(t.Context(), append([]string{"resolve-source"}, args...), &out, io.Discard)
		if err == nil || !strings.Contains(out.String(), `"reason":"placeholder"`) {
			t.Errorf("resolve-source %q = %v with output %q, want the Airlock lookup's placeholder refusal", args, err, out.String())
		}
	}
	for _, args := range [][]string{nil, {"1800000202", strings.Repeat("3", 40), "extra"}} {
		var out bytes.Buffer
		if err := runBuild(t.Context(), append([]string{"resolve-source"}, args...), &out, io.Discard); err == nil || out.Len() != 0 {
			t.Errorf("resolve-source %q = %v with output %q, want an arity refusal and no output", args, err, out.String())
		}
	}
}
