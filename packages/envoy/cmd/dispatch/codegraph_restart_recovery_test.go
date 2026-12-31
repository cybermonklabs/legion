package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/codegraphbases"
	"github.com/sjawhar/envoy/internal/dispatch/codegraphsched"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/stretchr/testify/require"
	batchv1 "k8s.io/api/batch/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	batchclient "k8s.io/client-go/kubernetes/typed/batch/v1"
	"k8s.io/client-go/rest"
)

//nolint:paralleltest // newBuildRestartFixture sets STORAGE_EMULATOR_HOST for the test process.
func TestC_R17RestartSettlesAgedOutPublication(t *testing.T) {
	for _, kind := range []codegraphsched.JobKind{codegraphsched.KindFull, codegraphsched.KindUpdate} {
		for _, state := range []string{"created-mark=true", "created-mark=false", "legacy-unsealed"} {
			t.Run(fmt.Sprintf("%s/%s", kind, state), func(t *testing.T) {
				f := newBuildRestartFixture(t)
				scheduler := f.scheduler()
				sequence, target, predecessor := int64(1), receiptCommit, ""
				if kind == codegraphsched.KindUpdate {
					predecessor = f.publishParent(scheduler)
					sequence, target = 2, restartNextCommit
				}

				marked := state != "created-mark=false"
				f.loseCreateResponse.Store(!marked)
				err := scheduler.Tick(t.Context())
				if marked {
					require.NoError(t, err)
				} else {
					require.ErrorContains(t, err, "fixture lost the create response after admission")
				}
				original, queued, created := f.attempt(sequence, 1)
				require.Equal(t, kind, original.Kind)
				require.Equal(t, target, original.Target)
				require.Equal(t, predecessor, original.Predecessor)
				require.NotEmpty(t, original.JobManifest)
				generation, receipts := f.publish(original)
				f.jobs.finish(original.Name, batchv1.JobComplete)
				job, err := f.backend.jobs.Get(t.Context(), original.Name, metav1.GetOptions{})
				require.NoError(t, err)
				require.NotEmpty(t, job.UID)
				require.True(t, codegraphJobFinished(job))
				require.Equal(t, marked, created != nil, "original attempt's created mark")
				if marked {
					require.Equal(t, string(job.UID), original.JobUID)
				} else {
					require.Empty(t, original.JobUID)
				}
				var started, finished *time.Time
				var previousResult *codegraphsched.Result
				require.NoError(t, f.db.QueryRow(t.Context(), `select job_create_started_at, finished_at, result
					from codegraph_attempts where job_name = $1`, original.Name).Scan(&started, &finished, &previousResult))
				require.NotNil(t, started)
				require.Nil(t, finished)
				require.Nil(t, previousResult)
				proof, err := f.backend.RunResult(t.Context(), original)
				require.NoError(t, err)
				requireJoinedRestartPublication(t, proof, generation, receipts)

				if state == "legacy-unsealed" {
					updated, err := f.db.Exec(t.Context(), `update codegraph_attempts set request = request - 'JobManifest' - 'JobNormalizationVersion'
						where job_name = $1 and finished_at is null`, original.Name)
					require.NoError(t, err)
					require.EqualValues(t, 1, updated.RowsAffected())
					request, _, _ := f.attempt(sequence, 1)
					require.Empty(t, request.JobManifest)
					require.Equal(t, original.JobUID, request.JobUID)
				}
				f.expire(original.Name, queued)
				beforePosts := f.posts.Load()
				require.EqualValues(t, sequence, beforePosts, "manager POSTs before restart")

				restarted := f.scheduler()
				require.NoError(t, restarted.Tick(t.Context()))
				var attemptOutcome, runState, runOutcome string
				var result *codegraphsched.Result
				require.NoError(t, f.db.QueryRow(t.Context(), `select a.outcome, a.finished_at, a.result, r.state, r.outcome
					from codegraph_attempts a join codegraph_runs r using (run_id)
					where a.job_name = $1 and a.run_id = $2`, original.Name, original.RunID).
					Scan(&attemptOutcome, &finished, &result, &runState, &runOutcome))
				require.NotNil(t, finished)
				require.WithinDuration(t, f.now, *finished, 0, "the original attempt closed on the restart tick")
				if attemptOutcome != "ok" || runState != "done" || runOutcome != "ok" {
					t.Errorf("aged-out publication must close the original attempt and run successfully: attempt=%q run=%q/%q", attemptOutcome, runState, runOutcome)
				} else {
					requireJoinedRestartPublication(t, result, generation, receipts)
				}
				f.now = f.now.Add(time.Minute)
				require.NoError(t, restarted.Tick(t.Context()))
				require.Equal(t, beforePosts, f.posts.Load(), "restart must not submit an extra Job after the first retry becomes due")
				var attempts int
				require.NoError(t, f.db.QueryRow(t.Context(), `select count(*) from codegraph_attempts where run_id = $1`, original.RunID).Scan(&attempts))
				require.Equal(t, 1, attempts, "the original run must have a single attempt")
			})
		}
	}
}

//nolint:paralleltest // newBuildRestartFixture sets STORAGE_EMULATOR_HOST for the test process.
func TestC_R17AgedOutUnmarkedUpdateFallsBackFromRetainedInvariant(t *testing.T) {
	ctx := t.Context()
	f := newBuildRestartFixture(t)
	scheduler := f.scheduler()
	predecessor := f.publishParent(scheduler)
	f.loseCreateResponse.Store(true)
	require.ErrorContains(t, scheduler.Tick(ctx), "fixture lost the create response after admission")
	update, queued, created := f.attempt(2, 1)
	require.Equal(t, codegraphsched.KindUpdate, update.Kind)
	require.Equal(t, restartNextCommit, update.Target)
	require.Equal(t, predecessor, update.Predecessor)
	require.NotEmpty(t, update.JobManifest)
	require.Nil(t, created)
	require.Empty(t, update.JobUID)
	require.NotEmpty(t, f.jobs.get(update.Name).UID)

	receipt := codegraphbases.RunResult{
		RepositoryID: fixedRetryRepoID, Job: update.Name, Attempt: update.Attempt, PodUID: uuid.NewString(),
		Generation: uuid.NewString(), Cluster: "fixture-central", Outcome: "invariant", Reason: "fixture database check failed",
		KubernetesServiceAccount: f.backend.config.namespace + "/" + f.backend.config.serviceAccount,
		GoogleAccount:            f.backend.config.googleAccount,
	}
	require.NoError(t, f.backend.store.WriteRunResult(ctx, fixedRetryCentral, fixedRetryRepo, update.Engine.Hash, receipt))
	f.jobs.finish(update.Name, batchv1.JobFailed)
	proof, err := f.backend.RunResult(ctx, update)
	require.NoError(t, err)
	require.NotNil(t, proof)
	require.Equal(t, "invariant", proof.Outcome)
	require.Equal(t, []string{receipt.PodUID}, proof.Pods)
	require.Len(t, proof.Receipts, 1)
	f.expire(update.Name, queued)
	require.NoError(t, f.scheduler().Tick(ctx))

	var saved codegraphsched.JobRequest
	var attemptOutcome, runState, runOutcome string
	var finished *time.Time
	var result *codegraphsched.Result
	require.NoError(t, f.db.QueryRow(ctx, `select a.request, a.outcome, a.finished_at, a.result, r.state, r.outcome
		from codegraph_attempts a join codegraph_runs r using (run_id)
		where a.job_name = $1 and a.run_id = $2`, update.Name, update.RunID).
		Scan(&saved, &attemptOutcome, &finished, &result, &runState, &runOutcome))
	require.Equal(t, "invariant", attemptOutcome, "aged-out update with a retained invariant must preserve that outcome without a recorded Job UID")
	require.Equal(t, "fallback", runState)
	require.Equal(t, "invariant", runOutcome)
	require.NotNil(t, finished)
	require.Empty(t, saved.JobUID)
	require.NotNil(t, result)
	require.Equal(t, proof.Receipts, result.Receipts)
	full, _, fullCreated := f.attempt(3, 1)
	require.NotNil(t, fullCreated)
	require.Equal(t, codegraphsched.KindFull, full.Kind)
	require.Equal(t, update.Target, full.Target)
	require.Equal(t, update.Predecessor, full.Predecessor)
	require.NotEqual(t, update.RunID, full.RunID)
	require.EqualValues(t, 3, f.posts.Load(), "one new full build after the aged-out update")
}

//nolint:paralleltest // The fixture sets STORAGE_EMULATOR_HOST and captures the default logger.
func TestC_R17ReplacementJobUIDMismatch(t *testing.T) {
	for _, tc := range []struct {
		name          string
		alreadyExists bool
		altered       bool
	}{
		{name: "manager-list/same-spec"},
		{name: "manager-list/altered-spec", altered: true},
		{name: "already-exists/altered-spec", alreadyExists: true, altered: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newBuildRestartFixture(t)
			ctx := t.Context()
			require.NoError(t, f.scheduler().Tick(ctx))
			original, _, created := f.attempt(1, 1)
			require.NotNil(t, created)
			job := f.jobs.get(original.Name)
			require.NotEmpty(t, original.JobUID)
			require.Equal(t, original.JobUID, string(job.UID))
			annotation := job.Annotations[codegraphJobSpecAnnotation]
			require.Len(t, annotation, 64)
			sealed, err := f.backend.sealedJob(original)
			require.NoError(t, err)
			sealedDigest, err := codegraphJobSpecHash(sealed)
			require.NoError(t, err)
			expected := fmt.Sprintf("%x", sealedDigest)
			replacement := job.DeepCopy()
			replacement.UID, replacement.ResourceVersion = "replacement-uid", "102"
			replacement.Spec.Selector = &metav1.LabelSelector{MatchLabels: map[string]string{batchv1.ControllerUidLabel: string(replacement.UID)}}
			replacement.Spec.Template.Labels[batchv1.ControllerUidLabel] = string(replacement.UID)
			replacement.Spec.Template.Labels["controller-uid"] = string(replacement.UID)
			if tc.altered {
				replacement.Spec.Template.Spec.Containers[0].Image = "example.invalid/builder:replacement"
			}
			digest, err := codegraphJobSpecHash(replacement)
			require.NoError(t, err)
			observed := fmt.Sprintf("%x", digest)
			if tc.altered {
				require.NotEqual(t, expected, observed, "changed spec in the replacement fixture")
			} else {
				require.Equal(t, expected, observed, "only the Job UID changed")
			}
			f.jobs.mu.Lock()
			f.jobs.jobs[original.Name] = *replacement
			f.jobs.mu.Unlock()
			f.jobs.finish(original.Name, batchv1.JobComplete)

			var mismatch *codegraphsched.JobSpecMismatch
			if tc.alreadyExists {
				adopted, err := f.backend.CreateJob(ctx, original, func() error { return nil })
				require.EqualValues(t, 2, f.posts.Load(), "adapter sent the conflicting POST")
				require.Zero(t, f.deletes.Load())
				require.Empty(t, adopted.UID, "AlreadyExists must not adopt the replacement UID")
				require.ErrorAs(t, err, &mismatch, "AlreadyExists must report the recorded-UID replacement as a spec mismatch")
				require.Equal(t, string(replacement.UID), mismatch.UID)
				require.Equal(t, expected, mismatch.ExpectedHash)
				require.Equal(t, observed, mismatch.ObservedHash)
				return
			}

			var logs logtest.Buffer
			logger := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
			t.Cleanup(func() { slog.SetDefault(logger) })
			leases, ok := f.db.(duty.Leases)
			require.True(t, ok, "fixture does not provide PostgreSQL leases")
			restarted := f.scheduler()
			var leaseGeneration int64
			var tickErr error
			require.True(t, duty.ExclusiveWatched(ctx, nil, leases, f.db, codegraphLease, f.now, 0,
				func(ctx context.Context, checkOwner func(context.Context) error) time.Time {
					leaseGeneration = duty.WatchedLeaseGeneration(ctx)
					tickErr = restarted.TickOwned(ctx, checkOwner)
					return f.now
				}))
			require.Positive(t, leaseGeneration)
			var saved codegraphsched.JobRequest
			var outcome, runState string
			var finished *time.Time
			var next time.Time
			require.NoError(t, f.db.QueryRow(ctx, `select a.request, a.outcome, a.finished_at, r.state, r.next_attempt_at
				from codegraph_attempts a join codegraph_runs r using (run_id)
				where a.job_name = $1 and a.run_id = $2`, original.Name, original.RunID).
				Scan(&saved, &outcome, &finished, &runState, &next))
			require.Equal(t, "job-spec-mismatch", outcome, "replacement Job must close the original attempt as job-spec-mismatch (tick error: %v)", tickErr)
			require.NotNil(t, finished)
			require.WithinDuration(t, f.now, *finished, 0)
			require.Equal(t, original.JobUID, saved.JobUID)
			require.NotNil(t, saved.JobMismatch)
			require.Equal(t, string(replacement.UID), saved.JobMismatch.UID)
			require.Equal(t, expected, saved.JobMismatch.ExpectedHash)
			require.Equal(t, observed, saved.JobMismatch.ObservedHash)
			require.Equal(t, annotation, saved.JobMismatch.ObservedAnnotation)
			require.Equal(t, leaseGeneration, saved.JobMismatch.LeaseGeneration)
			fields := strings.Fields(logs.Lines("msg=job-spec-mismatch"))
			for _, field := range []string{"job=" + original.Name, "uid=" + string(replacement.UID), "expected=" + expected, "observed=" + observed,
				"run=" + original.RunID, "attempt=1", fmt.Sprintf("lease_generation=%d", leaseGeneration)} {
				require.Contains(t, fields, field)
			}
			require.Zero(t, f.deletes.Load(), "a replacement UID is not the recorded Job")
			require.Equal(t, "open", runState)
			require.WithinDuration(t, f.now.Add(time.Minute), next, 0, "ordinary first retry wait")
			require.EqualValues(t, 1, f.posts.Load())
			f.now = next.Add(-time.Second)
			require.NoError(t, restarted.Tick(ctx))
			require.EqualValues(t, 1, f.posts.Load(), "no Job before the ordinary retry wait")
			f.now = next
			require.NoError(t, restarted.Tick(ctx))
			require.EqualValues(t, 2, f.posts.Load())
			retry, _, retryCreated := f.attempt(1, 2)
			require.NotNil(t, retryCreated)
			require.Equal(t, original.RunID, retry.RunID)
			require.Equal(t, original.Target, retry.Target)
			require.Equal(t, original.Kind, retry.Kind)
			require.NotEqual(t, original.Name, retry.Name)
			require.NotEmpty(t, retry.JobUID)
			require.NotEqual(t, string(replacement.UID), retry.JobUID)
		})
	}
}

const restartNextCommit = "cccccccccccccccccccccccccccccccccccccccc"

type buildRestartFixture struct {
	t                  *testing.T
	db                 codegraphsched.DB
	now                time.Time
	chain              string
	head               atomic.Value
	jobs               *fixedRetryJobs
	backend            *codegraphBackend
	posts, deletes     atomic.Int32
	loseCreateResponse atomic.Bool
}

func newBuildRestartFixture(t *testing.T) *buildRestartFixture {
	t.Helper()
	ctx := t.Context()
	f := &buildRestartFixture{
		t: t, db: storetest.Open(t).Pool, now: time.Unix(1000000, 0).UTC(),
		jobs: &fixedRetryJobs{jobs: make(map[string]batchv1.Job)},
	}
	f.head.Store(receiptCommit)
	storage := &fixedRetryStorage{objects: make(map[[2]string]fixedRetryObject)}
	mux := http.NewServeMux()
	mux.Handle("/storage/v1/", storage)
	mux.Handle("/upload/storage/v1/", storage)
	const namespace = "fixture-builds"
	const jobsPath = "/apis/batch/v1/namespaces/" + namespace + "/jobs"
	mux.HandleFunc(jobsPath, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			f.jobs.ServeHTTP(w, r)
			return
		}
		f.posts.Add(1)
		response := httptest.NewRecorder()
		f.jobs.ServeHTTP(response, r)
		switch {
		case response.Code == http.StatusCreated && f.loseCreateResponse.Swap(false):
			codegraphRestartStatus(w, http.StatusInternalServerError, metav1.StatusReasonInternalError, "fixture lost the create response after admission")
		case response.Code == http.StatusConflict:
			codegraphRestartStatus(w, http.StatusConflict, metav1.StatusReasonAlreadyExists, "fixture Job already exists")
		default:
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(response.Code)
			_, _ = w.Write(response.Body.Bytes())
		}
	})
	mux.HandleFunc(jobsPath+"/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			f.deletes.Add(1)
		}
		f.jobs.ServeHTTP(w, r)
	})
	mux.HandleFunc("GET /repos/example/fixed-target", func(w http.ResponseWriter, _ *http.Request) {
		fixedRetryReply(w, http.StatusOK, map[string]any{"id": fixedRetryRepoID, "full_name": "example/fixed-target", "default_branch": "main"})
	})
	mux.HandleFunc("GET /repos/example/fixed-target/git/ref/heads/main", func(w http.ResponseWriter, _ *http.Request) {
		fixedRetryReply(w, http.StatusOK, map[string]any{"ref": "refs/heads/main", "object": map[string]string{"sha": f.head.Load().(string)}})
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	t.Setenv("STORAGE_EMULATOR_HOST", server.URL)
	client, err := codegraphbases.NewClient(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = client.Close() })
	store := codegraphbases.Store{Client: client, Now: f.clock}
	engineHash, err := codegraphbases.ManifestEngineHash(json.RawMessage(fixedRetryJSON))
	require.NoError(t, err)
	engine := codegraphbases.Engine{Hash: engineHash, Release: fixedRetryRelease, Settings: map[string]string{}}
	buckets := codegraphbases.BucketPair{"us-west1": fixedRetryWest, "us-central1": fixedRetryCentral}
	for _, bucket := range buckets {
		storage.put(bucket, "v1/bucket-role.json", []byte(`{"role":"test"}`))
		require.NoError(t, store.InitializeIndex(ctx, bucket, fixedRetryRepo, fixedRetryRepoID, engine))
	}
	gitHub, err := githubapp.NewRepositoryReader(server.URL, func(context.Context, string, string) (string, int64, time.Time, error) {
		return "fixture-token", 1, time.Now().Add(time.Hour), nil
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
	f.backend = &codegraphBackend{
		jobs: manager.Jobs(namespace), store: store, github: gitHub, githubURL: server.URL,
		metrics: newCodegraphMetrics(metrics.New()), config: codegraphConfig{
			namespace: namespace, serviceAccount: "fixture-builder", googleAccount: "builder@example.invalid",
			image: "example.invalid/builder:fixture", queue: "fixture-queue", spotClass: spot, onDemandClass: onDemand, diskProfiles: profiles,
			test: buckets, production: codegraphbases.BucketPair{"us-west1": "fixture-restart-prod-west", "us-central1": "fixture-restart-prod-central"},
		},
	}
	_, err = f.db.Exec(ctx, `insert into codegraph_sources (test, repository_id, repo, default_branch) values (true, $1, $2, 'main')`, fixedRetryRepoID, fixedRetryRepo)
	require.NoError(t, err)
	_, err = f.db.Exec(ctx, `insert into codegraph_engines (test, hash, release, archive_sha256, engine_json, settings, state)
		values (true, $1, $2, $1, $3, '{}', 'active')`, engineHash, fixedRetryRelease, fixedRetryJSON)
	require.NoError(t, err)
	require.NoError(t, f.db.QueryRow(ctx, `insert into codegraph_chains (test, repository_id, engine_hash, next_gc_at)
		values (true, $1, $2, $3) returning chain_id::text`, fixedRetryRepoID, engineHash, f.now.Add(7*24*time.Hour)).Scan(&f.chain))
	return f
}

func codegraphRestartStatus(w http.ResponseWriter, status int, reason metav1.StatusReason, message string) {
	fixedRetryReply(w, status, metav1.Status{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Status"},
		Status: metav1.StatusFailure, Reason: reason, Code: int32(status), Message: message})
}

func (f *buildRestartFixture) clock() time.Time { return f.now }

func (f *buildRestartFixture) scheduler() *codegraphsched.Scheduler {
	backend := &codegraphBackend{
		config: f.backend.config, jobs: f.backend.jobs, store: f.backend.store,
		github: f.backend.github, githubURL: f.backend.githubURL, metrics: newCodegraphMetrics(metrics.New()),
	}
	return codegraphsched.NewTestOnly(f.db, backend, f.clock)
}

func (f *buildRestartFixture) publishParent(scheduler *codegraphsched.Scheduler) string {
	f.t.Helper()
	ctx := f.t.Context()
	require.NoError(f.t, scheduler.Tick(ctx))
	parent, _, created := f.attempt(1, 1)
	require.NotNil(f.t, created)
	generation, _ := f.publish(parent)
	f.jobs.finish(parent.Name, batchv1.JobComplete)
	require.NoError(f.t, scheduler.Tick(ctx))
	f.head.Store(restartNextCommit)
	markedChains, err := codegraphsched.NewAdmin(f.db, f.clock).MarkDue(ctx, fixedRetryRepo, "main", fixedRetryRepoID)
	require.NoError(f.t, err)
	require.EqualValues(f.t, 1, markedChains)
	return generation
}

func (f *buildRestartFixture) expire(name string, queued time.Time) {
	f.t.Helper()
	f.now = queued.Add(25 * time.Hour)
	f.jobs.mu.Lock()
	delete(f.jobs.jobs, name)
	f.jobs.mu.Unlock()
	_, err := f.backend.jobs.Get(f.t.Context(), name, metav1.GetOptions{})
	require.True(f.t, apierrors.IsNotFound(err), "expected the terminal Job to have aged out, got %v", err)
}

func (f *buildRestartFixture) attempt(sequence int64, number int) (codegraphsched.JobRequest, time.Time, *time.Time) {
	f.t.Helper()
	var request codegraphsched.JobRequest
	var queued time.Time
	var created *time.Time
	require.NoError(f.t, f.db.QueryRow(f.t.Context(), `select a.request, a.created_at, a.job_created_at
		from codegraph_attempts a join codegraph_runs r using (run_id)
		where r.test and r.chain_id = $1 and r.run_sequence = $2 and a.attempt_number = $3`, f.chain, sequence, number).
		Scan(&request, &queued, &created))
	return request, queued, created
}

func (f *buildRestartFixture) publish(request codegraphsched.JobRequest) (string, map[string]int64) {
	f.t.Helper()
	ctx := f.t.Context()
	store, config := f.backend.store, f.backend.config
	entry := codegraphbases.Entry{
		RepositoryID: fixedRetryRepoID, Generation: uuid.NewString(), Commit: request.Target, Tree: request.Target,
		Created: f.now, Run: request.RunID, RunSequence: request.RunSequence, Kind: string(request.Kind),
	}
	if request.Predecessor != "" {
		entry.Parent = &request.Predecessor
	}
	dir := writeReceiptHistoryGeneration(f.t, entry)
	pod := uuid.NewString()
	receipt := codegraphbases.RunResult{
		RepositoryID: fixedRetryRepoID, Job: request.Name, Attempt: request.Attempt, PodUID: pod,
		Generation: entry.Generation, Cluster: "fixture-central", GoogleAccount: config.googleAccount,
		KubernetesServiceAccount: config.namespace + "/" + config.serviceAccount,
		Buckets:                  make(map[string]codegraphbases.BucketResult),
	}
	for region, bucket := range config.test {
		status, published, err := store.PublishGeneration(ctx, bucket, fixedRetryRepo, storedCodegraphEngine(request.Engine), entry, dir)
		require.NoError(f.t, err)
		require.Equal(f.t, "ok", status, "publication to %s", region)
		require.Equal(f.t, entry.Generation, published.Generation)
		receipt.Buckets[region] = codegraphbases.BucketResult{Result: status, Entry: published.Generation}
	}
	require.NoError(f.t, store.WriteRunResult(ctx, fixedRetryCentral, fixedRetryRepo, request.Engine.Hash, receipt))
	object, err := codegraphbases.RunResultObjectName(fixedRetryRepo, fixedRetryRepoID, request.Engine.Hash, request.Name, pod)
	require.NoError(f.t, err)
	attrs, err := store.Client.Bucket(fixedRetryCentral).Object(object).Attrs(ctx)
	require.NoError(f.t, err)
	require.Positive(f.t, attrs.Generation)
	return entry.Generation, map[string]int64{"gs://" + fixedRetryCentral + "/" + object: attrs.Generation}
}

func requireJoinedRestartPublication(t *testing.T, result *codegraphsched.Result, generation string, receipts map[string]int64) {
	t.Helper()
	require.NotNil(t, result)
	require.Equal(t, receipts, result.Receipts)
	require.Len(t, result.Pods, 1)
	for _, region := range []string{"us-west1", "us-central1"} {
		bucket := result.Buckets[region]
		require.Equal(t, "ok", bucket.Result, "%s retained publication", region)
		require.Equal(t, generation, bucket.Entry)
		require.Contains(t, receipts, bucket.Receipt)
	}
}
