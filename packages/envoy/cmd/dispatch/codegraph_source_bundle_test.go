package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"cloud.google.com/go/storage"
	"github.com/sjawhar/envoy/internal/codegraphbases"
	"github.com/sjawhar/envoy/internal/codegraphbases/builder"
	"github.com/sjawhar/envoy/internal/codegraphbases/jobspec"
	"github.com/sjawhar/envoy/internal/dispatch/codegraphsched"
	"github.com/sjawhar/envoy/internal/dispatch/roles"
	"google.golang.org/api/option"
)

const (
	bundleFixtureRepo   = "github.com/example/private"
	bundleFixtureBucket = "example-dedicated-source"
	bundleFixtureRun    = "337fa45b-1e6b-4f13-bff3-797125a40002"
	bundleFixtureID     = 123456789
	bundleFixtureObject = "codegraph-source/v1/github.com/example/private/repositories/123456789/337fa45b-1e6b-4f13-bff3-797125a40002/2/9cd2f55822b7d3da97299959714dd944fb15d3b10a6d4c0e7aa7f3d92f5416e2.bundle"
	bundleFixtureToken  = "synthetic-source-bundle-token"
)

func bundleFixtureRequest() codegraphsched.JobRequest {
	source := codegraphsched.Source{Repo: bundleFixtureRepo, RepositoryID: bundleFixtureID, DefaultBranch: "main", Enabled: true, Test: true}
	return codegraphsched.JobRequest{
		Kind: codegraphsched.KindFetchProbe, Name: "cgb-fetch-probe-337fa45b1e6b4f13bff3797125a40002-2",
		RunID: bundleFixtureRun, ChainID: "fixture-chain", Attempt: 2, Test: true,
		Source: source,
		Target: strings.Repeat("a", 40), Engine: codegraphsched.Engine{Hash: strings.Repeat("1", 64), Test: true},
		Worker: "fixture-worker", ExpectedCluster: "fixture-cluster", ComputeClass: "fixture-spot",
		List: codegraphsched.SourceList{Sources: []codegraphsched.Source{source}},
	}
}

func bundleFixtureSettings() map[string]string {
	return map[string]string{
		"NAMESPACE": "fixture-builds", "BUILDER_IMAGE": "example.invalid/builder:fixture", "BUILDER_SERVICE_ACCOUNT": "fixture-builder",
		"BUILDER_GOOGLE_ACCOUNT": "builder@example.invalid", "QUEUE": "fixture-queue", "SPOT_CLASS": "fixture-spot", "ON_DEMAND_CLASS": "fixture-full",
		"BUCKETS": "us-west1=fixture-west,us-central1=fixture-central", "TEST_BUCKETS": "us-west1=fixture-test-west,us-central1=fixture-test-central",
		"MANAGER_PROJECT": "fixture-manager", "MANAGER_LOCATION": "fixture-location", "MANAGER_CLUSTER": "fixture-cluster",
		"PRIVATE_SOURCES": bundleFixtureRepo, "BROKER_URL": "https://broker.example.invalid", "BROKER_PROFILE": "GITHUB_CODEGRAPH_BASES_READ",
		"PROBE_WORKERS": `[{"worker":"fixture-worker","cluster":"fixture-cluster","computeClass":"fixture-spot"}]`,
		"DISK_PROFILES": fixtureDiskProfilesJSON(bundleFixtureID, strings.Repeat("1", 64), "fixture-spot", "fixture-full",
			codegraphsched.KindFetchProbe, codegraphsched.KindFull),
	}
}

func bundleFixtureConfig(t *testing.T, values map[string]string) (codegraphConfig, *settingProblems) {
	t.Helper()
	set, err := roles.Parse("codegraph-bases")
	if err != nil {
		t.Fatal(err)
	}
	env := readSettings(func(key string) (string, bool) {
		value, ok := values[strings.TrimPrefix(key, "DISPATCH_CODEGRAPH_")]
		return value, ok
	})
	problems := new(settingProblems)
	return configureCodegraph(env, set, problems), problems
}

func TestCodegraphSourceBundleSettingsRequireDedicatedBucketAndApprovedRepo(t *testing.T) {
	for _, row := range []struct {
		name, fallback, bucket, testOnly, refused string
	}{
		{name: "default off"},
		{name: "cleanup only", bucket: bundleFixtureBucket},
		{name: "approved explicit opt-in", fallback: bundleFixtureRepo, bucket: bundleFixtureBucket},
		{name: "missing bucket", fallback: bundleFixtureRepo, refused: "SOURCE_BUNDLE_BUCKET"},
		{name: "URI", fallback: bundleFixtureRepo, bucket: "gs://" + bundleFixtureBucket, refused: "SOURCE_BUNDLE_BUCKET"},
		{name: "production output bucket", fallback: bundleFixtureRepo, bucket: "fixture-west", refused: "SOURCE_BUNDLE_BUCKET"},
		{name: "test output bucket", fallback: bundleFixtureRepo, bucket: "fixture-test-central", refused: "SOURCE_BUNDLE_BUCKET"},
		{name: "public or unapproved source", fallback: "github.com/example/public", bucket: bundleFixtureBucket, refused: "SOURCE_BUNDLE_FALLBACK"},
		{name: "isolated scheduler", fallback: bundleFixtureRepo, bucket: bundleFixtureBucket, testOnly: "1", refused: "SOURCE_BUNDLE_BUCKET"},
	} {
		t.Run(row.name, func(t *testing.T) {
			values := bundleFixtureSettings()
			values["SOURCE_BUNDLE_BUCKET"], values["SOURCE_BUNDLE_FALLBACK"], values["TEST_ONLY"] = row.bucket, row.fallback, row.testOnly
			cfg, problems := bundleFixtureConfig(t, values)
			if row.refused != "" {
				if !problems.has("DISPATCH_CODEGRAPH_" + row.refused) {
					t.Fatalf("wrong configuration accepted: %+v", problems.found)
				}
				return
			}
			if err := problems.first(); err != nil {
				t.Fatal(err)
			}
			backend := codegraphBackend{config: cfg}
			want := ""
			if row.fallback != "" {
				want = bundleFixtureBucket
			}
			if got := backend.BundleBucket(bundleFixtureRequest()); got != want {
				t.Fatalf("selected bucket = %q, want %q", got, want)
			}
		})
	}
}

func TestCodegraphSourceBundleKeepsBrokerProbeAndPinsTheBundleProbe(t *testing.T) {
	values := bundleFixtureSettings()
	values["SOURCE_BUNDLE_BUCKET"], values["SOURCE_BUNDLE_FALLBACK"] = bundleFixtureBucket, bundleFixtureRepo
	cfg, problems := bundleFixtureConfig(t, values)
	if err := problems.first(); err != nil {
		t.Fatal(err)
	}
	cfg.privateSources = append(cfg.privateSources, "github.com/example/broker-only")
	backend := codegraphBackend{config: cfg}
	request := bundleFixtureRequest()
	for _, staged := range []bool{false, true} {
		if staged {
			request.Bundle = &codegraphsched.SourceBundle{Bucket: bundleFixtureBucket, Object: bundleFixtureObject}
			request.BundleEvidence = &codegraphsched.BundleEvidence{Generation: 17, Size: 9, CRC32C: 3808858755}
		}
		job, err := backend.render(request, false)
		if err != nil {
			t.Fatal(err)
		}
		pod := job.Spec.Template
		if pod.Annotations["theorem.dev/cluster"] != "fixture-cluster" || pod.Spec.NodeSelector["cloud.google.com/compute-class"] != "fixture-spot" || pod.Spec.RuntimeClassName != nil {
			t.Fatalf("probe lost its worker pin: %+v", pod)
		}
		var wire builder.Request
		if err := json.Unmarshal([]byte(pod.Spec.Containers[0].Args[3]), &wire); err != nil {
			t.Fatal(err)
		}
		if err := wire.Validate(jobspec.FetchProbe); err != nil {
			t.Fatalf("builder rejected rendered probe: %v", err)
		}
		if staged {
			if wire.Bundle == nil || wire.Bundle.Bucket != bundleFixtureBucket || wire.Bundle.Object != bundleFixtureObject ||
				wire.Bundle.Generation != 17 || wire.Bundle.Size != 9 || wire.Bundle.CRC32C != 3808858755 ||
				wire.Bundle.RepositoryID != bundleFixtureID || wire.RepositoryID != bundleFixtureID || wire.BrokerURL != "" || wire.BrokerProfile != "" {
				t.Fatalf("bundle probe carries wrong source transport: %+v", wire)
			}
			both, neither := wire, wire
			both.BrokerURL, neither.Bundle = "https://broker.example.invalid", nil
			if both.Validate(jobspec.FetchProbe) == nil || neither.Validate(jobspec.FetchProbe) == nil {
				t.Fatal("builder accepted a probe with both source transports or with neither")
			}
		} else if wire.Bundle != nil || wire.BrokerURL != "https://broker.example.invalid" || wire.BrokerProfile != "GITHUB_CODEGRAPH_BASES_READ" {
			t.Fatalf("ordinary probe lost its scoped broker: %+v", wire)
		}
	}
	for _, refusal := range []struct {
		change func(*codegraphsched.JobRequest)
		reason string
	}{
		{func(r *codegraphsched.JobRequest) { r.Bundle.Bucket = "wrong-source-bucket" }, "source bundle must match"},
		{func(r *codegraphsched.JobRequest) { r.Bundle.Object = "codegraph-source/acceptance/probe.txt" }, "source bundle must match"},
		{func(r *codegraphsched.JobRequest) { r.Source.Repo = "github.com/example/broker-only" }, "source bundle must match"},
		{func(r *codegraphsched.JobRequest) { r.Source.Repo = "github.com/example/unapproved" }, "fetch probe requires a pinned worker and a test source"},
		{func(r *codegraphsched.JobRequest) {
			r.Kind = codegraphsched.KindWithdraw
			r.Worker, r.ExpectedCluster, r.ComputeClass = "", "", ""
			r.Generation = "337fa45b-1e6b-4f13-bff3-797125a40003"
		}, "source bundle must match"},
		{func(r *codegraphsched.JobRequest) { r.Test = false }, "fetch probe requires a pinned worker and a test source"},
	} {
		candidate := request
		bundle := *request.Bundle
		candidate.Bundle = &bundle
		refusal.change(&candidate)
		if _, err := backend.render(candidate, false); err == nil || !strings.Contains(err.Error(), refusal.reason) {
			t.Fatalf("render returned %v for invalid bundle request %+v, want %q", err, candidate, refusal.reason)
		}
	}
}

func TestCodegraphSavedProbeRefusesStaleWorkerInventory(t *testing.T) {
	for _, test := range []struct {
		name      string
		inventory string
		spotClass string
	}{
		{"worker removed", `[{"worker":"another-worker","cluster":"another-cluster","computeClass":"fixture-spot"}]`, "fixture-spot"},
		{"worker moved", `[{"worker":"fixture-worker","cluster":"replacement-cluster","computeClass":"fixture-spot"}]`, "fixture-spot"},
		{"compute class changed", `[{"worker":"fixture-worker","cluster":"fixture-cluster","computeClass":"replacement-spot"}]`, "replacement-spot"},
	} {
		t.Run(test.name, func(t *testing.T) {
			values := bundleFixtureSettings()
			values["PROBE_WORKERS"] = test.inventory
			values["SPOT_CLASS"] = test.spotClass
			values["DISK_PROFILES"] = fixtureDiskProfilesJSON(bundleFixtureID, strings.Repeat("1", 64), test.spotClass, "fixture-full",
				codegraphsched.KindFetchProbe, codegraphsched.KindFull)
			values["SOURCE_BUNDLE_BUCKET"], values["SOURCE_BUNDLE_FALLBACK"] = bundleFixtureBucket, bundleFixtureRepo
			cfg, problems := bundleFixtureConfig(t, values)
			if err := problems.first(); err != nil {
				t.Fatal(err)
			}
			backend := codegraphBackend{config: cfg}
			request := bundleFixtureRequest()
			if _, err := backend.render(request, false); !errors.Is(err, codegraphsched.ErrJobRefused) || !strings.Contains(err.Error(), "differs from the current inventory") {
				t.Error("the manager would receive a broker probe with a stale worker pin")
			}
			request.Bundle = &codegraphsched.SourceBundle{Bucket: bundleFixtureBucket, Object: bundleFixtureObject}
			if err := backend.validateSourceBundle(request); !errors.Is(err, codegraphsched.ErrJobRefused) || !strings.Contains(err.Error(), "opted-in repository and pinned attempt") {
				t.Error("the scheduler would stage a bundle for a stale worker pin")
			}
			if _, err := backend.render(request, false); !errors.Is(err, codegraphsched.ErrJobRefused) || !strings.Contains(err.Error(), "differs from the current inventory") {
				t.Error("the manager would receive a bundle probe with a stale worker pin")
			}
		})
	}
}

func TestCodegraphSourceBundleFetchesOnePinnedCommitWithoutStoringItsCredential(t *testing.T) {
	origin := t.TempDir()
	bundleTestGit(t, origin, "init", "-q", "-b", "main")
	for _, content := range []string{"parent", "pinned", "branch tip"} {
		if err := os.WriteFile(filepath.Join(origin, "tracked"), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
		bundleTestGit(t, origin, "add", "tracked")
		bundleTestGit(t, origin, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", content)
	}
	parent := bundleTestGit(t, origin, "rev-parse", "HEAD~2")
	pinned := bundleTestGit(t, origin, "rev-parse", "HEAD~1")
	bundleTestGit(t, origin, "branch", "fixture-pinned", pinned)
	tip := bundleTestGit(t, origin, "rev-parse", "HEAD")
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	wrapper := filepath.Join(bin, "git")
	auth := base64.StdEncoding.EncodeToString([]byte("x-access-token:" + bundleFixtureToken))
	fixtureURL := (&url.URL{Scheme: "file", Path: origin}).String()
	script := fmt.Sprintf(`#!/bin/sh
set -eu
process_group() {
  read -r stat < "/proc/$1/stat"
  stat=${stat##*) }
  set -- $stat
  printf '%%s\n' "$3"
}
case " $* " in
  *' fetch '*)
    case " $* " in *' --depth=1 '*' https://github.com/example/private %s:refs/heads/codegraph-source '*) ;; *) exit 11 ;; esac
    case " $* " in *%s*|*%s*) exit 12 ;; esac
    [ "${GIT_CONFIG_VALUE_1:-}" = 'Authorization: Basic %s' ]
    [ "${GIT_TRACE+x}${GH_TOKEN+x}" = '' ]
    if [ -r "/proc/$$/stat" ]; then
      git_group=$(process_group "$$")
      test_group=$(process_group %d)
      [ -n "$git_group" ] && [ -n "$test_group" ] && [ "$git_group" != "$test_group" ] || exit 41
    fi
    exec env GIT_ALLOW_PROTOCOL=file %q -c %q "$@";;
  *)
    [ "${GIT_CONFIG_VALUE_1+x}" = '' ]
    exec %q "$@";;
esac
`, pinned, bundleFixtureToken, auth, auth, os.Getpid(), git, "url."+fixtureURL+".insteadOf=https://github.com/example/private", git)
	if err := os.WriteFile(wrapper, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	wrappedPath := bin + string(os.PathListSeparator) + os.Getenv("PATH")
	t.Setenv("PATH", wrappedPath)
	t.Setenv("GIT_TRACE", "1")
	t.Setenv("GH_TOKEN", "synthetic-ambient-token")
	work := t.TempDir()
	bundle, err := writeCodegraphSourceBundle(t.Context(), work, bundleFixtureRepo, pinned, bundleFixtureToken)
	if err != nil {
		t.Fatal(err)
	}
	if got := bundleTestGit(t, origin, "bundle", "list-heads", bundle); got != pinned+" refs/heads/codegraph-source" {
		t.Fatalf("bundle advertises %q, want only the pinned commit", got)
	}
	config, err := os.ReadFile(filepath.Join(work, "repository", "config"))
	if err != nil || bytes.Contains(config, []byte(bundleFixtureToken)) || bytes.Contains(config, []byte(auth)) {
		t.Fatalf("temporary Git config could not be verified or retained credentials: %v", err)
	}
	t.Setenv("PATH", strings.TrimPrefix(wrappedPath, bin+string(os.PathListSeparator)))
	checkout := filepath.Join(t.TempDir(), "checkout")
	if err := builder.CheckoutSource(t.Context(), builder.SourceInputs{
		Repo: bundleFixtureRepo, RepositoryID: bundleFixtureID, Commit: pinned, Dir: checkout, BundlePath: bundle,
	}); err != nil {
		t.Fatal(err)
	}
	if got := bundleTestGit(t, checkout, "rev-list", "HEAD"); got != pinned {
		t.Fatalf("restored history is %q, want only %s", got, pinned)
	}
	for _, unwanted := range []string{parent, tip} {
		if err := exec.CommandContext(t.Context(), git, "-C", checkout, "cat-file", "-e", unwanted).Run(); err == nil {
			t.Fatalf("bundle included unwanted commit %s", unwanted)
		}
	}
	t.Setenv("PATH", wrappedPath)
	bad := fmt.Sprintf("#!/bin/sh\ncase \" $* \" in *' fetch '*) printf '%%s\\n' %s %s >&2; exit 44;; esac\nexec %q \"$@\"\n", bundleFixtureToken, auth, git)
	if err := os.WriteFile(wrapper, []byte(bad), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := writeCodegraphSourceBundle(t.Context(), t.TempDir(), bundleFixtureRepo, pinned, bundleFixtureToken); err == nil || strings.Contains(err.Error(), bundleFixtureToken) || strings.Contains(err.Error(), auth) {
		t.Fatalf("fetch failure did not suppress credential output: %v", err)
	}
}

// A run's first bundle fetch takes the default branch at depth one; the commit it gets is the run's
// target (ruling 213 items 2 and 9), and the bundle holds that commit alone.
func TestCodegraphSourceFetchOfTheDefaultBranchTakesItsTipAtDepthOne(t *testing.T) {
	origin := t.TempDir()
	bundleTestGit(t, origin, "init", "-q", "-b", "main")
	for _, content := range []string{"parent", "tip"} {
		if err := os.WriteFile(filepath.Join(origin, "tracked"), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
		bundleTestGit(t, origin, "add", "tracked")
		bundleTestGit(t, origin, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", content)
	}
	parent := bundleTestGit(t, origin, "rev-parse", "HEAD~1")
	tip := bundleTestGit(t, origin, "rev-parse", "HEAD")
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	fixtureURL := (&url.URL{Scheme: "file", Path: origin}).String()
	script := fmt.Sprintf(`#!/bin/sh
set -eu
case " $* " in
  *' fetch '*)
    case " $* " in *' --depth=1 '*' https://github.com/example/private refs/heads/main:refs/heads/codegraph-source '*) ;; *) exit 11 ;; esac
    exec env GIT_ALLOW_PROTOCOL=file %q -c %q "$@";;
  *)
    exec %q "$@";;
esac
`, git, "url."+fixtureURL+".insteadOf=https://github.com/example/private", git)
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	work := t.TempDir()
	repository, commit, err := fetchCodegraphSource(t.Context(), work, bundleFixtureRepo, "refs/heads/main", bundleFixtureToken, nil)
	if err != nil {
		t.Fatal(err)
	}
	if commit != tip {
		t.Fatalf("the fetch of the default branch found %s, want its tip %s", commit, tip)
	}
	if got := bundleTestGit(t, repository, "rev-list", "refs/heads/codegraph-source"); got != tip {
		t.Fatalf("the fetch holds %q, want the tip %s alone at depth one", got, tip)
	}
	if err := exec.CommandContext(t.Context(), git, "-C", repository, "cat-file", "-e", parent).Run(); err == nil {
		t.Fatalf("the fetch included the parent %s", parent)
	}
	bundle, err := bundleCodegraphSource(t.Context(), work, repository)
	if err != nil {
		t.Fatal(err)
	}
	if got := bundleTestGit(t, origin, "bundle", "list-heads", bundle); got != tip+" refs/heads/codegraph-source" {
		t.Fatalf("bundle advertises %q, want the tip alone", got)
	}
	if _, _, err := fetchCodegraphSource(t.Context(), t.TempDir(), bundleFixtureRepo, "refs/heads/main~1", bundleFixtureToken, nil); err == nil {
		t.Fatal("a fetch of a ref that is not a literal branch ran")
	}
}

func bundleTestGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", append([]string{"-C", dir}, args...)...)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_CONFIG_NOSYSTEM=1", "LC_ALL=C"}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func TestCodegraphSourceBundleStorageReusesAnUncertainCreateAndDeletesByGeneration(t *testing.T) {
	const uploadBody = "fixture bundle bytes"
	var mu sync.Mutex
	var object map[string]any
	var uploads, deletes int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/storage/v1/b/"+bundleFixtureBucket+"/o":
			if r.URL.Query().Get("prefix") != bundleFixtureObject {
				t.Errorf("unexpected lookup prefix: %s", r.URL)
			}
			items := []map[string]any{}
			if object != nil {
				items = append(items, object)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"items": items})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/b/"+bundleFixtureBucket+"/o"):
			uploads++
			if r.URL.Query().Get("ifGenerationMatch") != "0" || r.URL.Query().Get("uploadType") != "multipart" || object != nil {
				t.Errorf("write was not create-only with a new object: %s", r.URL)
				http.Error(w, "bad upload", http.StatusPreconditionFailed)
				return
			}
			_, media, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
			if err != nil {
				t.Error(err)
				http.Error(w, "bad content type", http.StatusBadRequest)
				return
			}
			reader := multipart.NewReader(r.Body, media["boundary"])
			meta, err := reader.NextPart()
			if err != nil || json.NewDecoder(meta).Decode(&object) != nil {
				t.Error("could not read upload metadata")
				http.Error(w, "invalid metadata", http.StatusBadRequest)
				return
			}
			data, err := reader.NextPart()
			if err != nil {
				t.Error(err)
				http.Error(w, "missing data", http.StatusBadRequest)
				return
			}
			body, err := io.ReadAll(data)
			if err != nil || string(body) != uploadBody || object["name"] != bundleFixtureObject || object["crc32c"] == nil {
				t.Errorf("unexpected upload metadata/body: %v %q %v", object, body, err)
			}
			object["bucket"], object["generation"], object["size"], object["timeCreated"] = bundleFixtureBucket, "17", fmt.Sprint(len(body)), "2026-01-01T00:00:00Z"
			w.WriteHeader(http.StatusPreconditionFailed)
			_, _ = io.WriteString(w, `{"error":{"code":412,"message":"create response was lost"}}`)
		case r.Method == http.MethodDelete && r.URL.Path == "/storage/v1/b/"+bundleFixtureBucket+"/o/"+bundleFixtureObject:
			if r.URL.Query().Get("ifGenerationMatch") != "17" || object == nil {
				t.Errorf("delete was not bound to generation 17: %s", r.URL)
			}
			deletes++
			object = nil
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected Cloud Storage request: %s %s", r.Method, r.URL)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	client := bundleFixtureStorage(t, server.URL)
	backend := codegraphBackend{store: codegraphbases.Store{Client: client}, config: codegraphConfig{sourceBundleBucket: bundleFixtureBucket}}
	request := bundleFixtureRequest()
	request.Bundle = &codegraphsched.SourceBundle{Bucket: bundleFixtureBucket, Object: bundleFixtureObject}
	path := filepath.Join(t.TempDir(), "fixture.bundle")
	if err := os.WriteFile(path, []byte(uploadBody), 0600); err != nil {
		t.Fatal(err)
	}
	fills := 0
	fill := func(context.Context) (string, error) { fills++; return path, nil }
	for range 2 {
		if err := backend.ensureSourceBundle(t.Context(), request, fill); err != nil {
			t.Fatal(err)
		}
	}
	wrong := request
	wrong.Target = strings.Repeat("b", 40)
	if err := backend.ensureSourceBundle(t.Context(), wrong, fill); err == nil {
		t.Fatal("reused an existing object that named a different commit")
	}
	wantEvidence := codegraphsched.BundleEvidence{Generation: 17, Size: int64(len(uploadBody)), CRC32C: crc32.Checksum([]byte(uploadBody), codegraphBundleCRC)}
	if actual, err := backend.InspectBundle(t.Context(), request); err != nil || actual != wantEvidence {
		t.Fatalf("the pinned bundle did not reproduce its sealed evidence: got %+v, want %+v, err=%v", actual, wantEvidence, err)
	}
	for _, fault := range []struct{ field, value string }{
		{"size", "1"},
		{"crc32c", "AAAAAA=="},
	} {
		mu.Lock()
		original := object[fault.field]
		object[fault.field] = fault.value
		mu.Unlock()
		if evidence, err := backend.InspectBundle(t.Context(), request); !errors.Is(err, codegraphsched.ErrSourceBundleInvalid) || evidence != (codegraphsched.BundleEvidence{}) {
			t.Errorf("server %s disagreed with upload metadata without a definitive rejection: evidence=%+v err=%v", fault.field, evidence, err)
		}
		mu.Lock()
		object[fault.field] = original
		mu.Unlock()
	}
	if err := backend.DeleteBundle(t.Context(), *request.Bundle, 0); err == nil {
		t.Fatal("deletion accepted an unverified object generation")
	}
	if err := backend.DeleteBundle(t.Context(), *request.Bundle, wantEvidence.Generation); err != nil {
		t.Fatal(err)
	}
	if evidence, err := backend.InspectBundle(t.Context(), request); err != nil || evidence != (codegraphsched.BundleEvidence{}) {
		t.Fatalf("completed lookup of the deleted object returned evidence=%+v err=%v", evidence, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if fills != 1 || uploads != 1 || deletes != 1 || object != nil {
		t.Fatalf("prepare, create and delete counts = %d, %d, %d, object=%v", fills, uploads, deletes, object)
	}
}

func TestCodegraphLegacyBundleKeyIsRefusedWithoutAccessingStorage(t *testing.T) {
	const legacyObject = "codegraph-source/attempts/337fa45b-1e6b-4f13-bff3-797125a40002/2.bundle"
	values := bundleFixtureSettings()
	values["SOURCE_BUNDLE_BUCKET"], values["SOURCE_BUNDLE_FALLBACK"] = bundleFixtureBucket, bundleFixtureRepo
	cfg, problems := bundleFixtureConfig(t, values)
	if err := problems.first(); err != nil {
		t.Fatal(err)
	}
	request := bundleFixtureRequest()
	request.Bundle = &codegraphsched.SourceBundle{Bucket: bundleFixtureBucket, Object: legacyObject}
	backend := codegraphBackend{config: cfg}
	if _, err := backend.PrepareBundle(t.Context(), request, nil); !errors.Is(err, codegraphsched.ErrJobRefused) {
		t.Fatalf("PrepareBundle accepted a legacy object key: %v", err)
	}
	if _, err := backend.CreateJob(t.Context(), request, func() error { return nil }); !errors.Is(err, codegraphsched.ErrJobRefused) {
		t.Fatalf("CreateJob accepted a legacy object key: %v", err)
	}
	if _, err := backend.render(request, false); !errors.Is(err, codegraphsched.ErrJobRefused) {
		t.Fatalf("render accepted a legacy object key: %v", err)
	}
	if _, err := backend.InspectBundle(t.Context(), request); !errors.Is(err, codegraphsched.ErrJobRefused) {
		t.Fatalf("InspectBundle accepted a legacy object key: %v", err)
	}
	if err := backend.DeleteBundle(t.Context(), *request.Bundle, 17); err == nil {
		t.Fatal("DeleteBundle accepted a legacy object key")
	}
}

func TestCodegraphSourceBundleDistinguishesAmbiguousAndRejectedUploads(t *testing.T) {
	for _, tc := range []struct {
		name      string
		status    int
		uncertain bool
	}{
		{name: "temporarily unavailable", status: http.StatusServiceUnavailable, uncertain: true},
		{name: "upload forbidden", status: http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			var lists, uploads int
			request := bundleFixtureRequest()
			request.Bundle = &codegraphsched.SourceBundle{Bucket: bundleFixtureBucket, Object: bundleFixtureObject}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				switch r.Method {
				case http.MethodPost:
					uploads++
					if r.URL.Query().Get("ifGenerationMatch") != "0" {
						t.Errorf("upload was not create-only: %s", r.URL)
					}
					_, _ = io.Copy(io.Discard, r.Body)
					w.WriteHeader(tc.status)
					_, _ = fmt.Fprintf(w, `{"error":{"code":%d,"message":"fixture upload response"}}`, tc.status)
				case http.MethodGet:
					lists++
					if r.URL.Query().Get("prefix") != bundleFixtureObject {
						t.Errorf("looked up the wrong object: %s", r.URL)
					}
					if lists < 3 || !tc.uncertain {
						_, _ = io.WriteString(w, `{"items":[]}`)
						return
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"items": []map[string]any{{
						"bucket": bundleFixtureBucket, "name": bundleFixtureObject, "generation": "17",
						"size": "9", "crc32c": "4waSgw==", "contentType": "application/x-git-bundle",
						"metadata": map[string]string{"repo": bundleFixtureRepo, "repository-id": "123456789", "commit": request.Target, "size": "9", "crc32c": "3808858755"},
					}}})
				default:
					t.Errorf("unexpected storage request: %s %s", r.Method, r.URL)
					http.NotFound(w, r)
				}
			}))
			t.Cleanup(server.Close)
			backend := codegraphBackend{
				store:  codegraphbases.Store{Client: bundleFixtureStorage(t, server.URL)},
				config: codegraphConfig{sourceBundleBucket: bundleFixtureBucket},
			}
			path := filepath.Join(t.TempDir(), "payload.bundle")
			if err := os.WriteFile(path, []byte("123456789"), 0600); err != nil {
				t.Fatal(err)
			}
			err := backend.ensureSourceBundle(t.Context(), request, func(context.Context) (string, error) { return path, nil })
			if err == nil || !strings.Contains(err.Error(), "fixture upload response") ||
				errors.Is(err, codegraphsched.ErrSourceBundleWriteUnconfirmed) != tc.uncertain {
				t.Errorf("upload returned %v, want an error with uncertain=%t", err, tc.uncertain)
			}
			if tc.uncertain {
				want := codegraphsched.BundleEvidence{Generation: 17, Size: 9, CRC32C: 3808858755}
				if evidence, err := backend.InspectBundle(t.Context(), request); err != nil || evidence != want {
					t.Errorf("the late create at the same key returned evidence=%+v error=%v", evidence, err)
				}
			}
			mu.Lock()
			defer mu.Unlock()
			wantLists := 2
			if tc.uncertain {
				wantLists++
			}
			if lists != wantLists || uploads != 1 {
				t.Fatalf("saw %d listings and %d uploads, want %d and 1", lists, uploads, wantLists)
			}
		})
	}
}

func TestCodegraphSourceBundleListRequiresEveryPage(t *testing.T) {
	for _, test := range []struct {
		name      string
		refuseOn  int
		wantCalls int
	}{
		{"complete listing", 0, 2},
		{"first page refused", 1, 1},
		{"second page refused", 2, 2},
	} {
		t.Run(test.name, func(t *testing.T) {
			var mu sync.Mutex
			calls := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				calls++
				token := r.URL.Query().Get("pageToken")
				if r.Method != http.MethodGet || r.URL.Path != "/storage/v1/b/"+bundleFixtureBucket+"/o" ||
					r.URL.Query().Get("prefix") != "codegraph-source/v1/" ||
					(calls == 1 && token != "") || (calls == 2 && token != "next-page") || calls > 2 {
					t.Errorf("unexpected bundle list request %d: %s %s", calls, r.Method, r.URL)
					http.NotFound(w, r)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				switch {
				case calls == test.refuseOn:
					w.WriteHeader(http.StatusForbidden)
					_, _ = io.WriteString(w, `{"error":{"code":403,"message":"fixture refused list permission"}}`)
				case calls == 1:
					_ = json.NewEncoder(w).Encode(map[string]any{
						"items": []map[string]string{{
							"name": bundleFixtureObject, "generation": "17", "timeCreated": "2026-01-01T01:00:00Z",
						}},
						"nextPageToken": "next-page",
					})
				default:
					_, _ = io.WriteString(w, `{"items":[]}`)
				}
			}))
			t.Cleanup(server.Close)
			client := bundleFixtureStorage(t, server.URL)
			backend := codegraphBackend{store: codegraphbases.Store{Client: client}, config: codegraphConfig{sourceBundleBucket: bundleFixtureBucket}}
			objects, err := backend.ListBundles(t.Context())
			if test.refuseOn != 0 {
				if err == nil || !strings.Contains(err.Error(), "fixture refused list permission") || len(objects) != 0 {
					t.Fatalf("refused list page returned objects=%v, error=%v", objects, err)
				}
			} else if err != nil || len(objects) != 1 || objects[0].Object != bundleFixtureObject || objects[0].Generation != 17 {
				t.Fatalf("complete listing returned objects=%v, error=%v", objects, err)
			}
			mu.Lock()
			defer mu.Unlock()
			if calls != test.wantCalls {
				t.Errorf("list made %d requests, want %d", calls, test.wantCalls)
			}
		})
	}
}

func TestCodegraphSourceBundleVerifiesTestMarkersBeforeStaging(t *testing.T) {
	values := bundleFixtureSettings()
	values["SOURCE_BUNDLE_BUCKET"], values["SOURCE_BUNDLE_FALLBACK"] = bundleFixtureBucket, bundleFixtureRepo
	cfg, problems := bundleFixtureConfig(t, values)
	if err := problems.first(); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || !strings.HasSuffix(r.URL.Path, "/o/v1/bucket-role.json") {
			t.Errorf("stage reached an external operation before test-marker acceptance: %s %s", r.Method, r.URL)
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"role":"production"}`)
	}))
	t.Cleanup(server.Close)
	backend := codegraphBackend{config: cfg, store: codegraphbases.Store{Client: bundleFixtureStorage(t, server.URL)}}
	request := bundleFixtureRequest()
	request.Bundle = &codegraphsched.SourceBundle{Bucket: bundleFixtureBucket, Object: bundleFixtureObject}
	if _, err := backend.PrepareBundle(t.Context(), request, nil); err == nil || !strings.Contains(err.Error(), `has role "production"`) {
		t.Fatalf("expected test-marker refusal before staging, got %v", err)
	}
}

func bundleFixtureStorage(t *testing.T, endpoint string) *storage.Client {
	t.Helper()
	client, err := storage.NewClient(t.Context(), option.WithEndpoint(endpoint+"/storage/v1/"), option.WithoutAuthentication(), storage.WithJSONReads())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	return client
}
