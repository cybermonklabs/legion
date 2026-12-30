package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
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
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/codegraphbases"
	"github.com/sjawhar/envoy/internal/codegraphbases/builder"
	"github.com/sjawhar/envoy/internal/codegraphbases/jobspec"
	"github.com/sjawhar/envoy/internal/dispatch/codegraphsched"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/stretchr/testify/require"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	batchclient "k8s.io/client-go/kubernetes/typed/batch/v1"
	"k8s.io/client-go/rest"
)

const (
	fixedRetryRepo    = "github.com/example/fixed-target"
	fixedRetryRepoID  = 9617
	fixedRetryWest    = "fixture-retry-test-west"
	fixedRetryCentral = "fixture-retry-test-central"
	fixedRetrySource  = "fixture-retry-source"
	fixedRetryRelease = "v1.0.0-fixture"
	fixedRetryJSON    = `{"cli":"fixture"}`
	fixedRetryDB      = "fixture sealed database\n"
	fixedRetryRefusal = "fixture West database upload refused"
)

// Not parallel: the builder reads the Pod identity and emulator endpoints from the environment.
func TestCodegraphFixedTargetRegionalUploadRetryAndFailureGauge(t *testing.T) {
	ctx := t.Context()
	db := storetest.Open(t).Pool
	now := time.Unix(1000000, 0).UTC()
	branchCreated := now.Format(time.RFC3339)
	head, tree, bundle := fixedRetryGitBundle(t)
	engineHash, err := codegraphbases.ManifestEngineHash(json.RawMessage(fixedRetryJSON))
	require.NoError(t, err)
	engine := codegraphbases.Engine{Hash: engineHash, Release: fixedRetryRelease, Settings: map[string]string{}}
	archive := fixedRetryEngine(t, engineHash, head, tree)
	archiveHash := fmt.Sprintf("%x", sha256.Sum256(archive))

	storage := &fixedRetryStorage{objects: make(map[[2]string]fixedRetryObject), failWest: true}
	jobs := &fixedRetryJobs{jobs: make(map[string]batchv1.Job)}
	mux := http.NewServeMux()
	mux.Handle("/storage/v1/", storage)
	mux.Handle("/upload/storage/v1/", storage)
	mux.Handle("/apis/batch/v1/namespaces/fixture-builds/jobs", jobs)
	mux.Handle("/apis/batch/v1/namespaces/fixture-builds/jobs/", jobs)
	mux.HandleFunc("GET /repos/example/fixed-target", func(w http.ResponseWriter, r *http.Request) {
		fixedRetryReply(w, http.StatusOK, map[string]any{"id": fixedRetryRepoID, "full_name": "example/fixed-target", "default_branch": "main"})
	})
	mux.HandleFunc("GET /repos/example/fixed-target/git/ref/heads/main", func(w http.ResponseWriter, r *http.Request) {
		fixedRetryReply(w, http.StatusOK, map[string]any{"ref": "refs/heads/main", "object": map[string]string{"sha": head}})
	})
	mux.HandleFunc("GET /repos/example/fixed-target/activity", func(w http.ResponseWriter, r *http.Request) {
		fixedRetryReply(w, http.StatusOK, []map[string]string{{"ref": "refs/heads/main", "activity_type": "branch_creation", "after": head, "timestamp": branchCreated}})
	})
	mux.HandleFunc("GET /release/"+fixedRetryRelease+"/SHA256SUMS", func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprintf(w, "%s  codegraph-linux-x64.tar.gz\n", archiveHash)
	})
	mux.HandleFunc("GET /release/"+fixedRetryRelease+"/codegraph-linux-x64.tar.gz", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(archive)
	})
	for path, value := range map[string]string{
		"instance/attributes/cluster-name":        "fixture-central",
		"instance/service-accounts/default/email": "builder@example.invalid",
		"instance/zone":                           "projects/123/zones/us-central1-a",
	} {
		mux.HandleFunc("GET /computeMetadata/v1/"+path, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Metadata-Flavor", "Google")
			_, _ = io.WriteString(w, value)
		})
	}
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	t.Setenv("STORAGE_EMULATOR_HOST", server.URL)
	t.Setenv("GCE_METADATA_HOST", strings.TrimPrefix(server.URL, "http://"))
	t.Setenv("CODEGRAPH_BASES_FAULT", "")
	storageClient, err := codegraphbases.NewClient(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = storageClient.Close() })
	store := codegraphbases.Store{Client: storageClient}
	for _, bucket := range []string{fixedRetryWest, fixedRetryCentral} {
		storage.put(bucket, "v1/bucket-role.json", []byte(`{"role":"test"}`))
		require.NoError(t, store.InitializeIndex(ctx, bucket, fixedRetryRepo, fixedRetryRepoID, engine))
	}
	gitHub, err := githubapp.NewRepositoryReader(server.URL, func(context.Context, string, string) (string, int64, time.Time, error) {
		return "", 0, time.Time{}, githubapp.ErrNoInstallation
	})
	require.NoError(t, err)
	managerConfig := &rest.Config{Host: server.URL, ContentConfig: rest.ContentConfig{ContentType: "application/json"}}
	managerHTTP, err := codegraphManagerHTTPClient(managerConfig)
	require.NoError(t, err)
	manager, err := batchclient.NewForConfigAndClient(managerConfig, managerHTTP)
	require.NoError(t, err)
	const spot, onDemand = "fixture-spot", "fixture-full"
	profiles, err := codegraphsched.ParseDiskProfiles(fixtureDiskProfilesJSON(fixedRetryRepoID, engineHash, spot, onDemand, codegraphsched.KindFull, codegraphsched.KindUpdate))
	require.NoError(t, err)
	registry := metrics.New()
	backend := &codegraphBackend{
		jobs: manager.Jobs("fixture-builds"), store: store, github: gitHub, githubURL: server.URL,
		metrics: newCodegraphMetrics(registry), config: codegraphConfig{
			namespace: "fixture-builds", serviceAccount: "fixture-builder", googleAccount: "builder@example.invalid",
			image: "example.invalid/builder:fixture", queue: "fixture-queue", spotClass: spot, onDemandClass: onDemand, diskProfiles: profiles,
			test:       codegraphbases.BucketPair{"us-west1": fixedRetryWest, "us-central1": fixedRetryCentral},
			production: codegraphbases.BucketPair{"us-west1": "fixture-retry-prod-west", "us-central1": "fixture-retry-prod-central"},
		},
	}
	_, err = db.Exec(ctx, `insert into codegraph_sources (test, repository_id, repo, default_branch) values (true, $1, $2, 'main')`, fixedRetryRepoID, fixedRetryRepo)
	require.NoError(t, err)
	_, err = db.Exec(ctx, `insert into codegraph_engines (test, hash, release, archive_sha256, engine_json, settings, state)
		values (true, $1, $2, $3, $4, '{}', 'active')`, engineHash, fixedRetryRelease, archiveHash, fixedRetryJSON)
	require.NoError(t, err)
	var chain string
	require.NoError(t, db.QueryRow(ctx, `insert into codegraph_chains (test, repository_id, engine_hash, next_gc_at)
		values (true, $1, $2, $3) returning chain_id::text`, fixedRetryRepoID, engineHash, now.Add(time.Hour)).Scan(&chain))
	scheduler := codegraphsched.NewTestOnly(db, backend, func() time.Time { return now })

	tick := func() {
		t.Helper()
		require.NoError(t, scheduler.Tick(ctx))
	}
	repair := func() {
		t.Helper()
		require.NoError(t, scheduler.Repair(ctx))
		tick()
	}
	requireGauge := func(want int) {
		t.Helper()
		scrape := httptest.NewRecorder()
		registry.Handler().ServeHTTP(scrape, httptest.NewRequest(http.MethodGet, "/metrics", nil))
		wantLine := fmt.Sprintf("envoy_dispatch_codegraph_chain_failing{repo=%q,engine=%q,test=\"true\"} %d", fixedRetryRepo, engineHash, want)
		require.Contains(t, strings.Split(scrape.Body.String(), "\n"), wantLine, "fixed-target failure gauge")
	}
	latest := func(run string, number int) codegraphsched.JobRequest {
		t.Helper()
		var request codegraphsched.JobRequest
		var createdAt *time.Time
		require.NoError(t, db.QueryRow(ctx, `select a.request, a.job_created_at from codegraph_attempts a join codegraph_runs r using (run_id)
			where r.test and r.chain_id = $1 order by r.run_sequence desc, a.attempt_number desc limit 1`, chain).Scan(&request, &createdAt))
		require.NotNil(t, createdAt, "attempt %d was admitted", number)
		require.Equal(t, number, request.Attempt)
		require.Equal(t, head, request.Target, "attempt %d changed the fixed target", number)
		if run != "" {
			require.Equal(t, run, request.RunID, "attempt %d changed the run ID", number)
		}
		return request
	}
	runState := func(run, phase, wantState, wantOutcome string, wantRuns, wantAttempts int) time.Time {
		t.Helper()
		var state, outcome, target string
		var next time.Time
		var runs, attempts int
		require.NoError(t, db.QueryRow(ctx, `select state, outcome, request->>'Target', next_attempt_at,
			(select count(*) from codegraph_runs where test and chain_id = $1),
			(select count(*) from codegraph_attempts where run_id = r.run_id)
			from codegraph_runs r where test and chain_id = $1 and run_id = $2`, chain, run).Scan(&state, &outcome, &target, &next, &runs, &attempts))
		require.Equal(t, wantState, state, "%s changed run %s", phase, run)
		require.Equal(t, wantOutcome, outcome, "%s run outcome", phase)
		require.Equal(t, head, target, "%s changed target", phase)
		require.Equal(t, wantRuns, runs, "%s run count", phase)
		require.Equal(t, wantAttempts, attempts, "%s attempt count", phase)
		return next
	}
	finish := func(request codegraphsched.JobRequest, wantOutcome, west, central string) codegraphsched.Result {
		t.Helper()
		job := jobs.get(request.Name)
		require.NotEmpty(t, job.UID, "manager did not receive Job %s", request.Name)
		require.Equal(t, request.JobUID, string(job.UID))
		args := job.Spec.Template.Spec.Containers[0].Args
		require.GreaterOrEqual(t, len(args), 4, "rendered builder arguments")
		require.Equal(t, []string{"build", string(request.Kind), "--request"}, args[:3])
		var input builder.Request
		require.NoError(t, json.Unmarshal([]byte(args[3]), &input))
		require.Equal(t, head, input.Commit)
		require.Equal(t, request.RunID, input.Run)
		prefix, err := codegraphbases.RepositoryObjectPrefix("", input.Repo, input.RepositoryID)
		require.NoError(t, err)
		input.ReleaseBaseURL = server.URL + "/release/"
		input.Bundle = &builder.SourceBundle{Bucket: fixedRetrySource, Object: "acceptance/" + input.Run + "/" + prefix + "source.bundle", RepositoryID: input.RepositoryID}
		storage.put(input.Bundle.Bucket, input.Bundle.Object, bundle)
		podUID := uuid.NewString()
		t.Setenv("POD_JOB_NAME", job.Name)
		t.Setenv("POD_UID", podUID)
		t.Setenv("POD_NAMESPACE", job.Namespace)
		t.Setenv("POD_SERVICE_ACCOUNT", job.Spec.Template.Spec.ServiceAccountName)
		status := batchv1.JobComplete
		err = builder.Execute(ctx, jobspec.Kind(request.Kind), input, io.Discard)
		if wantOutcome == "upload" {
			require.ErrorContains(t, err, fixedRetryRefusal, "attempt %d must reach the West database upload", request.Attempt)
			status = batchv1.JobFailed
		} else {
			require.NoError(t, err, "repair builder")
		}
		jobs.finish(job.Name, status)
		tick()
		var outcome string
		var finished *time.Time
		var result *codegraphsched.Result
		require.NoError(t, db.QueryRow(ctx, `select outcome, finished_at, result from codegraph_attempts where job_name = $1`, request.Name).Scan(&outcome, &finished, &result))
		require.NotNil(t, finished, "settled attempt %s", request.Name)
		require.Equal(t, wantOutcome, outcome, "attempt %s terminal outcome", request.Name)
		require.NotNil(t, result, "attempt %s terminal receipt was lost", request.Name)
		require.Equal(t, []string{podUID}, result.Pods)
		receipt, err := codegraphbases.RunResultObjectName(input.Repo, input.RepositoryID, engineHash, request.Name, podUID)
		require.NoError(t, err)
		receipt = "gs://" + fixedRetryCentral + "/" + receipt
		require.Positive(t, result.Receipts[receipt], "attempt %s did not settle from its terminal object version", request.Name)
		for region, want := range map[string]string{"us-west1": west, "us-central1": central} {
			got := result.Buckets[region]
			require.Equal(t, want, got.Result, "attempt %s regional result in %s", request.Name, region)
			require.Equal(t, receipt, got.Receipt, "attempt %s regional receipt in %s", request.Name, region)
		}
		return *result
	}

	tick()
	original := latest("", 1)
	require.Equal(t, codegraphsched.KindFull, original.Kind)
	requireGauge(0)
	var centralGeneration string
	waits := []time.Duration{time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute}
	for attempt := 1; attempt <= 5; attempt++ {
		request := latest(original.RunID, attempt)
		require.Equal(t, original.RunSequence, request.RunSequence)
		centralStatus := "skipped"
		if attempt == 1 {
			centralStatus = "ok"
		}
		result := finish(request, "upload", "upload", centralStatus)
		if attempt == 1 {
			centralGeneration = result.Buckets["us-central1"].Entry
			require.NotEmpty(t, centralGeneration)
		}
		require.Equal(t, centralGeneration, result.Buckets["us-central1"].Entry)
		if attempt == 5 {
			break
		}
		wait := waits[attempt-1]
		due := now.Add(wait)
		phase := fmt.Sprintf("repair during attempt %d's %s backoff", attempt, wait)
		require.WithinDuration(t, due, runState(original.RunID, "settle regional upload failure", "open", "upload", 1, attempt), 0)
		now = due.Add(-time.Second)
		if wait >= 4*time.Minute {
			repair()
		} else {
			tick()
		}
		require.WithinDuration(t, due, runState(original.RunID, phase, "open", "upload", 1, attempt), 0, phase)
		now = due
		tick()
	}
	runState(original.RunID, "exhaustion", "failed", "upload", 1, 5)
	var state, reason string
	require.NoError(t, db.QueryRow(ctx, `select state, last_error from codegraph_chains where test and chain_id = $1`, chain).Scan(&state, &reason))
	require.Equal(t, "failing", state)
	require.Equal(t, "upload", reason)
	requireGauge(1)

	storage.allowWestUploads()
	repair()
	recovered := latest("", 1)
	require.NotEqual(t, original.RunID, recovered.RunID, "repair must start a new run after exhaustion")
	require.Equal(t, original.RunSequence+1, recovered.RunSequence)
	require.Equal(t, codegraphsched.KindUpdate, recovered.Kind)
	require.Equal(t, centralGeneration, recovered.Predecessor)
	runState(original.RunID, "repair admitted", "failed", "upload", 2, 5)
	requireGauge(1)
	result := finish(recovered, "ok", "ok", "skipped")
	require.Equal(t, centralGeneration, result.Buckets["us-central1"].Entry)
	runState(recovered.RunID, "repair settled", "done", "ok", 2, 1)
	require.NoError(t, db.QueryRow(ctx, `select state, last_error from codegraph_chains where test and chain_id = $1`, chain).Scan(&state, &reason))
	require.Equal(t, "ready", state)
	require.Empty(t, reason)
	requireGauge(0)

	for _, region := range []struct{ name, bucket, generation, run string }{
		{"us-west1", fixedRetryWest, result.Buckets["us-west1"].Entry, recovered.RunID},
		{"us-central1", fixedRetryCentral, centralGeneration, original.RunID},
	} {
		index, err := store.ReadIndexForEngine(ctx, region.bucket, fixedRetryRepo, fixedRetryRepoID, engine)
		require.NoError(t, err, "%s index", region.name)
		require.Len(t, index.Entries, 1, "%s index", region.name)
		entry := index.Entries[0]
		require.Equal(t, head, entry.Commit)
		require.Equal(t, region.generation, entry.Generation)
		require.Equal(t, region.run, entry.Run)
		dir := t.TempDir()
		_, err = store.Download(ctx, region.bucket, fixedRetryRepo, fixedRetryRepoID, engineHash, entry, dir)
		require.NoError(t, err, "%s indexed generation must be usable", region.name)
		raw, err := os.ReadFile(filepath.Join(dir, "codegraph.db"))
		require.NoError(t, err)
		require.Equal(t, fixedRetryDB, string(raw))
	}
}

func fixedRetryGitBundle(t *testing.T) (head, tree string, bundle []byte) {
	t.Helper()
	dir := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "git", args...)
		cmd.Dir = dir
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_CONFIG_NOSYSTEM=1"}
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, "git %v: %s", args, out)
		return strings.TrimSpace(string(out))
	}
	git("init", "-q", "--template=", "--object-format=sha1", "-b", "main")
	git("-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "fixed target", "--allow-empty")
	head, tree = git("rev-parse", "HEAD"), git("rev-parse", "HEAD^{tree}")
	path := filepath.Join(dir, "source.bundle")
	git("bundle", "create", path, "refs/heads/main")
	bundle, err := os.ReadFile(path)
	require.NoError(t, err)
	return head, tree, bundle
}

func fixedRetryEngine(t *testing.T, hash, head, tree string) []byte {
	t.Helper()
	script := fmt.Sprintf(`#!/bin/sh
set -eu
[ "$1" = base ]
if [ "$2" = engine-id ]; then
  printf '%%s\n' '{"hash":%q}'
  exit
fi
[ "$#" = 8 ] && [ "$4" = %q ] && [ "$7" = --generation ]
case "$2" in
  build) [ "$5" = --commit ] && [ "$6" = %q ]; parent=null ;;
  update)
    [ "$5" = --parent ]
    parent=\"$6\"
    printf '\000codegraph-parse-complete 0 e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855\n' > "$CODEGRAPH_TRACE_PARSE"
    ;;
  *) exit 1 ;;
esac
printf '%%s\n' '{"phase":"parse","event":"start","wallMs":0}' '{"phase":"parse","wallMs":1}' > "$CODEGRAPH_TRACE_SHARED_PHASES"
store=$(sed -n 's/.*"store":"\([^"]*\)".*/\1/p' "$CODEGRAPH_SHARED_CONFIG")
dir="$store/$4/bases/$8"
mkdir -p "$dir"
printf '%%s\n' %q > "$dir/codegraph.db"
: > "$dir/lease"
printf '{"repo":"%%s","repositoryId":%d,"generation":"%%s","commit":%q,"tree":%q,"parent":%%s,"engine":%s,"files":[]}\n' "$4" "$8" "$parent" > "$dir/manifest.json"
cat "$dir/manifest.json"
`, hash, fixedRetryRepo, head, strings.TrimSuffix(fixedRetryDB, "\n"), fixedRetryRepoID, head, tree, fixedRetryJSON)
	var result bytes.Buffer
	zip := gzip.NewWriter(&result)
	archive := tar.NewWriter(zip)
	require.NoError(t, archive.WriteHeader(&tar.Header{
		Name: "codegraph-linux-x64/bin/codegraph", Mode: 0755, Size: int64(len(script)), Typeflag: tar.TypeReg,
	}))
	_, err := io.WriteString(archive, script)
	require.NoError(t, err)
	require.NoError(t, archive.Close())
	require.NoError(t, zip.Close())
	return result.Bytes()
}

func fixedRetryReply(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

type fixedRetryJobs struct {
	mu   sync.Mutex
	jobs map[string]batchv1.Job
}

func (m *fixedRetryJobs) get(name string) batchv1.Job {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.jobs[name]
}

func (m *fixedRetryJobs) finish(name string, status batchv1.JobConditionType) {
	m.mu.Lock()
	defer m.mu.Unlock()
	job := m.jobs[name]
	job.Status.Conditions = []batchv1.JobCondition{{Type: status, Status: corev1.ConditionTrue}}
	m.jobs[name] = job
}

func (m *fixedRetryJobs) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()
	const path = "/apis/batch/v1/namespaces/fixture-builds/jobs"
	switch {
	case r.URL.Path == path && r.Method == http.MethodGet:
		list := batchv1.JobList{TypeMeta: metav1.TypeMeta{APIVersion: "batch/v1", Kind: "JobList"}, Items: []batchv1.Job{}}
		for _, job := range m.jobs {
			list.Items = append(list.Items, job)
		}
		fixedRetryReply(w, http.StatusOK, list)
	case r.URL.Path == path && r.Method == http.MethodPost:
		var job batchv1.Job
		if err := json.NewDecoder(r.Body).Decode(&job); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if _, exists := m.jobs[job.Name]; exists {
			http.Error(w, "unexpected duplicate Job submission", http.StatusConflict)
			return
		}
		job.UID = types.UID(uuid.NewString())
		job.CreationTimestamp = metav1.Now()
		m.jobs[job.Name] = job
		fixedRetryReply(w, http.StatusCreated, job)
	case r.Method == http.MethodGet:
		job, found := m.jobs[strings.TrimPrefix(r.URL.Path, path+"/")]
		if !found {
			http.NotFound(w, r)
			return
		}
		fixedRetryReply(w, http.StatusOK, job)
	default:
		http.NotFound(w, r)
	}
}

type fixedRetryObject struct {
	version int64
	body    []byte
}

type fixedRetryStorage struct {
	mu       sync.Mutex
	objects  map[[2]string]fixedRetryObject
	version  int64
	failWest bool
}

func (s *fixedRetryStorage) put(bucket, name string, body []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.save([2]string{bucket, name}, body)
}

func (s *fixedRetryStorage) save(key [2]string, body []byte) fixedRetryObject {
	s.version++
	object := fixedRetryObject{version: s.version, body: body}
	s.objects[key] = object
	return object
}

func (s *fixedRetryStorage) allowWestUploads() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failWest = false
}

func (s *fixedRetryStorage) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.EscapedPath(), "/upload")
	bucket, objectPath, _ := strings.Cut(strings.TrimPrefix(path, "/storage/v1/b/"), "/")
	name, err := url.PathUnescape(strings.TrimPrefix(objectPath, "o/"))
	if err != nil || bucket == "" {
		http.NotFound(w, r)
		return
	}
	query := r.URL.Query()
	s.mu.Lock()
	defer s.mu.Unlock()
	if r.Method == http.MethodPost && objectPath == "o" {
		name, body, err := fixedRetryUpload(r)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if s.failWest && bucket == fixedRetryWest && strings.HasSuffix(name, "/codegraph.db.zst") {
			fixedRetryReply(w, http.StatusForbidden, map[string]any{"error": map[string]any{"code": http.StatusForbidden, "message": fixedRetryRefusal}})
			return
		}
		key := [2]string{bucket, name}
		if match := query.Get("ifGenerationMatch"); match != "" && match != strconv.FormatInt(s.objects[key].version, 10) {
			fixedRetryReply(w, http.StatusPreconditionFailed, map[string]any{"error": map[string]any{"code": http.StatusPreconditionFailed, "message": "generation changed"}})
			return
		}
		fixedRetryReply(w, http.StatusOK, fixedRetryObjectAttrs(bucket, name, s.save(key, body)))
		return
	}
	if r.Method != http.MethodGet {
		http.NotFound(w, r)
		return
	}
	if objectPath == "o" {
		var items []map[string]string
		for key, object := range s.objects {
			if key[0] == bucket && strings.HasPrefix(key[1], query.Get("prefix")) {
				items = append(items, fixedRetryObjectAttrs(bucket, key[1], object))
			}
		}
		fixedRetryReply(w, http.StatusOK, map[string]any{"items": items})
		return
	}
	object, exists := s.objects[[2]string{bucket, name}]
	if !exists || (query.Has("generation") && query.Get("generation") != strconv.FormatInt(object.version, 10)) {
		fixedRetryReply(w, http.StatusNotFound, map[string]any{"error": map[string]any{"code": http.StatusNotFound, "message": "object not found"}})
		return
	}
	if query.Get("alt") == "media" {
		w.Header().Set("X-Goog-Generation", strconv.FormatInt(object.version, 10))
		w.Header().Set("Content-Length", strconv.Itoa(len(object.body)))
		_, _ = w.Write(object.body)
		return
	}
	fixedRetryReply(w, http.StatusOK, fixedRetryObjectAttrs(bucket, name, object))
}

func fixedRetryUpload(r *http.Request) (string, []byte, error) {
	_, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil {
		return "", nil, err
	}
	parts := multipart.NewReader(r.Body, params["boundary"])
	metadata, err := parts.NextPart()
	if err != nil {
		return "", nil, err
	}
	var attrs struct{ Name string }
	if err := json.NewDecoder(metadata).Decode(&attrs); err != nil {
		return "", nil, err
	}
	media, err := parts.NextPart()
	if err != nil {
		return "", nil, err
	}
	body, err := io.ReadAll(media)
	return attrs.Name, body, err
}

func fixedRetryObjectAttrs(bucket, name string, object fixedRetryObject) map[string]string {
	var crc [4]byte
	binary.BigEndian.PutUint32(crc[:], crc32.Checksum(object.body, crc32.MakeTable(crc32.Castagnoli)))
	return map[string]string{
		"bucket": bucket, "name": name, "generation": strconv.FormatInt(object.version, 10),
		"size": strconv.Itoa(len(object.body)), "crc32c": base64.StdEncoding.EncodeToString(crc[:]),
	}
}
