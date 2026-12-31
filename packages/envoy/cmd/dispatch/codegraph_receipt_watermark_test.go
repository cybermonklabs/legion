package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/codegraphbases"
	"github.com/sjawhar/envoy/internal/dispatch/codegraphsched"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/stretchr/testify/require"
	batchv1 "k8s.io/api/batch/v1"
	batchclient "k8s.io/client-go/kubernetes/typed/batch/v1"
	"k8s.io/client-go/rest"
)

// Not parallel: the Storage client reads the emulator endpoint from the environment.
func TestCodegraphReceiptHistorySurvivesFailedHaltWrite(t *testing.T) {
	ctx := t.Context()
	db := storetest.Open(t).Pool
	now := time.Unix(1000000, 0).UTC()
	clock := func() time.Time { return now }
	target := func(sequence int64) string { return fmt.Sprintf("%040x", sequence) }
	hash, err := codegraphbases.ManifestEngineHash(json.RawMessage(fixedRetryJSON))
	require.NoError(t, err)
	engine := codegraphbases.Engine{Hash: hash, Release: fixedRetryRelease, Settings: map[string]string{}}
	indexName, err := codegraphbases.IndexObjectName(fixedRetryRepo, fixedRetryRepoID, hash)
	require.NoError(t, err)

	objects := &fixedRetryStorage{objects: make(map[[2]string]fixedRetryObject)}
	jobs := &fixedRetryJobs{jobs: make(map[string]batchv1.Job)}
	var head atomic.Value
	head.Store(target(2))
	var denyCentral atomic.Bool
	var centralReads, deniedCentralReads, managerPosts atomic.Int32
	const refusal = "fixture refused Central index media"
	mux := http.NewServeMux()
	centralIndex := "/storage/v1/b/" + fixedRetryCentral + "/o/" + indexName
	mux.HandleFunc("/storage/v1/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == centralIndex && r.URL.Query().Get("alt") == "media" {
			if denyCentral.Load() {
				deniedCentralReads.Add(1)
				fixedRetryReply(w, http.StatusForbidden, map[string]any{"error": map[string]any{
					"code": http.StatusForbidden, "message": refusal,
				}})
				return
			}
			centralReads.Add(1)
		}
		objects.ServeHTTP(w, r)
	})
	mux.Handle("/upload/storage/v1/", objects)
	const jobsPath = "/apis/batch/v1/namespaces/fixture-builds/jobs"
	mux.HandleFunc(jobsPath, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			managerPosts.Add(1)
		}
		jobs.ServeHTTP(w, r)
	})
	mux.Handle(jobsPath+"/", jobs)
	mux.HandleFunc("GET /repos/example/fixed-target", func(w http.ResponseWriter, r *http.Request) {
		fixedRetryReply(w, http.StatusOK, map[string]any{"id": fixedRetryRepoID, "full_name": "example/fixed-target", "default_branch": "main"})
	})
	mux.HandleFunc("GET /repos/example/fixed-target/git/ref/heads/main", func(w http.ResponseWriter, r *http.Request) {
		fixedRetryReply(w, http.StatusOK, map[string]any{"ref": "refs/heads/main", "object": map[string]string{"sha": head.Load().(string)}})
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	t.Setenv("STORAGE_EMULATOR_HOST", server.URL)
	client, err := codegraphbases.NewClient(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = client.Close() })
	store := codegraphbases.Store{Client: client, Now: clock}
	buckets := codegraphbases.BucketPair{"us-west1": fixedRetryWest, "us-central1": fixedRetryCentral}
	for _, bucket := range buckets {
		objects.put(bucket, "v1/bucket-role.json", []byte(`{"role":"test"}`))
		require.NoError(t, store.WriteIndex(ctx, bucket, fixedRetryRepo, fixedRetryRepoID, codegraphbases.Index{Engine: engine}, 0))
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
	profiles, err := codegraphsched.ParseDiskProfiles(fixtureDiskProfilesJSON(fixedRetryRepoID, hash, spot, onDemand, codegraphsched.KindFull, codegraphsched.KindUpdate))
	require.NoError(t, err)
	config := codegraphConfig{
		namespace: "fixture-builds", serviceAccount: "fixture-builder", googleAccount: "builder@example.invalid",
		image: "example.invalid/builder:fixture", queue: "fixture-queue", spotClass: spot, onDemandClass: onDemand, diskProfiles: profiles,
		test: buckets, production: codegraphbases.BucketPair{"us-west1": "fixture-watermark-prod-west", "us-central1": "fixture-watermark-prod-central"},
	}
	newScheduler := func() (*codegraphsched.Scheduler, *receiptHistoryPorts, *metrics.Registry) {
		registry := metrics.New()
		ports := &receiptHistoryPorts{codegraphBackend: &codegraphBackend{
			jobs: manager.Jobs(config.namespace), store: store, github: gitHub, githubURL: server.URL,
			metrics: newCodegraphMetrics(registry), config: config,
		}}
		return codegraphsched.NewTestOnly(db, ports, clock), ports, registry
	}

	_, err = db.Exec(ctx, `insert into codegraph_sources (test, repository_id, repo, default_branch) values (true, $1, $2, 'main')`, fixedRetryRepoID, fixedRetryRepo)
	require.NoError(t, err)
	_, err = db.Exec(ctx, `insert into codegraph_engines (test, hash, release, archive_sha256, engine_json, settings, state)
		values (true, $1, $2, $1, $3, '{}', 'active')`, hash, engine.Release, fixedRetryJSON)
	require.NoError(t, err)
	var chain string
	require.NoError(t, db.QueryRow(ctx, `insert into codegraph_chains (test, repository_id, engine_hash, last_run_sequence, next_gc_at)
		values (true, $1, $2, 1, $3) returning chain_id::text`, fixedRetryRepoID, hash, now.Add(time.Hour)).Scan(&chain))
	type chainRow struct {
		state, reason string
		lastIssued    int64
	}
	readChain := func() chainRow {
		t.Helper()
		var row chainRow
		require.NoError(t, db.QueryRow(ctx, `select state, last_error, last_run_sequence from codegraph_chains
			where test and chain_id = $1`, chain).Scan(&row.state, &row.reason, &row.lastIssued))
		return row
	}
	readAttempt := func(sequence int64, kind codegraphsched.JobKind, predecessor string) codegraphsched.JobRequest {
		t.Helper()
		var request codegraphsched.JobRequest
		var run, runTarget, jobName string
		var attempt int
		require.NoError(t, db.QueryRow(ctx, `select r.run_id::text, r.request->>'Target', a.attempt_number, a.job_name, a.request
			from codegraph_runs r join codegraph_attempts a using (run_id)
			where r.test and r.chain_id = $1 and r.run_sequence = $2 and a.job_created_at is not null`, chain, sequence).
			Scan(&run, &runTarget, &attempt, &jobName, &request), "issued sequence %d", sequence)
		require.Equal(t, target(sequence), runTarget)
		require.Equal(t, target(sequence), request.Target)
		require.Equal(t, sequence, request.RunSequence)
		require.Equal(t, run, request.RunID)
		require.Equal(t, 1, attempt)
		require.Equal(t, 1, request.Attempt)
		require.Equal(t, kind, request.Kind)
		require.Equal(t, predecessor, request.Predecessor)
		require.Equal(t, jobName, request.Name)
		require.NotEmpty(t, request.JobManifest)
		job := jobs.get(jobName)
		require.NotEmpty(t, job.UID, "manager did not receive Job %s", jobName)
		require.Equal(t, string(job.UID), request.JobUID)
		input, err := sealedCodegraphBuilderRequest(&job)
		require.NoError(t, err)
		require.Equal(t, string(kind), job.Spec.Template.Spec.Containers[0].Args[1])
		require.Equal(t, target(sequence), input.Commit)
		require.Equal(t, run, input.Run)
		require.Equal(t, sequence, input.RunSequence)
		require.Equal(t, 1, input.Attempt)
		require.Equal(t, predecessor, input.Predecessor)
		require.EqualValues(t, sequence-1, managerPosts.Load(), "manager POSTs through sequence %d", sequence)
		return request
	}
	markPush := func(sequence int64) {
		t.Helper()
		head.Store(target(sequence))
		marked, err := codegraphsched.NewAdmin(db, clock).MarkDue(ctx, fixedRetryRepo, "main", fixedRetryRepoID)
		require.NoError(t, err)
		require.EqualValues(t, 1, marked)
	}
	publishWest := func(request codegraphsched.JobRequest) (codegraphbases.Entry, string) {
		t.Helper()
		entry := codegraphbases.Entry{
			RepositoryID: fixedRetryRepoID, Generation: fmt.Sprintf("01234567-89ab-4cde-8f01-%012x", request.RunSequence),
			Commit: request.Target, Tree: request.Target, Created: now, Run: request.RunID,
			RunSequence: request.RunSequence, Kind: string(request.Kind),
		}
		if request.Predecessor != "" {
			entry.Parent = &request.Predecessor
		}
		dir := writeReceiptHistoryGeneration(t, entry)
		status, sealed, err := store.PublishGeneration(ctx, fixedRetryWest, fixedRetryRepo, engine, entry, dir)
		require.NoError(t, err)
		require.Equal(t, "ok", status)
		return sealed, dir
	}
	finishJob := func(request codegraphsched.JobRequest, west codegraphbases.Entry, bucket, pod, centralStatus string) {
		t.Helper()
		require.NoError(t, store.WriteRunResult(ctx, bucket, fixedRetryRepo, hash, codegraphbases.RunResult{
			RepositoryID: fixedRetryRepoID, Job: request.Name, Attempt: request.Attempt,
			PodUID: pod, Generation: west.Generation, Cluster: "fixture-worker",
			KubernetesServiceAccount: config.namespace + "/" + config.serviceAccount, GoogleAccount: config.googleAccount,
			Buckets: map[string]codegraphbases.BucketResult{
				"us-west1":    {Result: "ok", Entry: west.Generation},
				"us-central1": {Result: centralStatus},
			},
		}))
		jobStatus := batchv1.JobComplete
		if centralStatus == "upload" {
			jobStatus = batchv1.JobFailed
		}
		jobs.finish(request.Name, jobStatus)
	}
	readCentralObject := func() fixedRetryObject {
		objects.mu.Lock()
		defer objects.mu.Unlock()
		return objects.objects[[2]string{fixedRetryCentral, indexName}]
	}

	scheduler, ports, _ := newScheduler()
	require.NoError(t, scheduler.Tick(ctx))
	initial := readAttempt(2, codegraphsched.KindFull, "")
	require.Equal(t, chainRow{state: "ready", lastIssued: 2}, readChain())
	central := codegraphbases.Entry{
		RepositoryID: fixedRetryRepoID, Generation: receiptGenCenter, Commit: receiptCommit, Tree: receiptCommit,
		Created: now, Run: receiptRun, RunSequence: 7, Kind: string(codegraphsched.KindFull),
	}
	status, _, err := store.PublishGeneration(ctx, fixedRetryCentral, fixedRetryRepo, engine, central, writeReceiptHistoryGeneration(t, central))
	require.NoError(t, err)
	require.Equal(t, "ok", status)
	originalCentral := readCentralObject()
	require.Positive(t, originalCentral.version)
	require.NotEmpty(t, originalCentral.body)
	centralIndexBeforeOutage, err := store.ReadIndexForEngine(ctx, fixedRetryCentral, fixedRetryRepo, fixedRetryRepoID, engine)
	require.NoError(t, err)
	require.Len(t, centralIndexBeforeOutage.Entries, 1)
	storedCentral := centralIndexBeforeOutage.Entries[0]
	require.Equal(t, central.Generation, storedCentral.Generation)
	require.Equal(t, central.RunSequence, storedCentral.RunSequence)
	require.Equal(t, central.Run, storedCentral.Run)
	require.Equal(t, central.Commit, storedCentral.Commit)
	west, dir := publishWest(initial)
	status, lateEntry, err := store.PublishGeneration(ctx, fixedRetryCentral, fixedRetryRepo, engine, west, dir)
	require.NoError(t, err)
	require.Equal(t, "superseded", status)
	require.Empty(t, lateEntry.Generation)
	finishJob(initial, west, fixedRetryCentral, receiptPodCenter, status)

	_, err = db.Exec(ctx, fmt.Sprintf(`
		create sequence receipt_halt_write_attempts;
		create function reject_receipt_halt_write() returns trigger language plpgsql as $$
		begin
			perform nextval('receipt_halt_write_attempts');
			raise exception 'fixture rejected sequence-history-lost write';
		end $$;
		create trigger reject_receipt_halt_write before update on codegraph_chains
			for each row when (new.test and new.chain_id = '%s'::uuid and new.last_error = 'sequence-history-lost')
			execute function reject_receipt_halt_write();`, chain))
	require.NoError(t, err)
	var triggered bool
	require.NoError(t, db.QueryRow(ctx, `select is_called from receipt_halt_write_attempts`).Scan(&triggered))
	require.False(t, triggered)
	require.ErrorContains(t, scheduler.Tick(ctx), "fixture rejected sequence-history-lost write")
	var writeAttempts int64
	require.NoError(t, db.QueryRow(ctx, `select is_called, last_value from receipt_halt_write_attempts`).Scan(&triggered, &writeAttempts))
	require.True(t, triggered, "PostgreSQL never attempted the halt write")
	require.EqualValues(t, 1, writeAttempts)
	require.Equal(t, chainRow{state: "ready", lastIssued: 2}, readChain())
	require.Empty(t, ports.alerts)
	require.EqualValues(t, 1, managerPosts.Load())
	require.NotNil(t, ports.result)
	joined := ports.result.Buckets["us-central1"]
	require.Equal(t, "superseded", joined.Result)
	require.Equal(t, central.Generation, joined.Entry)
	require.NotNil(t, joined.ObservedIndex)
	require.Equal(t, fixedRetryCentral, joined.ObservedIndex.Bucket)
	require.Equal(t, []codegraphbases.Entry{storedCentral}, joined.ObservedIndex.Entries)
	receiptObject, err := codegraphbases.RunResultObjectName(fixedRetryRepo, fixedRetryRepoID, hash, initial.Name, receiptPodCenter)
	require.NoError(t, err)
	require.Equal(t, "gs://"+fixedRetryCentral+"/"+receiptObject, joined.Receipt)
	require.Positive(t, ports.result.Receipts[joined.Receipt])
	_, err = db.Exec(ctx, `drop trigger reject_receipt_halt_write on codegraph_chains;
		drop function reject_receipt_halt_write(); drop sequence receipt_halt_write_attempts;`)
	require.NoError(t, err)
	t.Logf("Central verified sequence %d over row %d, and PostgreSQL rejected the only halt write", central.RunSequence, readChain().lastIssued)

	denyCentral.Store(true)
	restarted, restartedPorts, registry := newScheduler()
	address := codegraphsched.Chain{ID: chain, Source: initial.Source, Engine: initial.Engine}
	requireWestReadable := func(entry codegraphbases.Entry) {
		t.Helper()
		states, err := restartedPorts.ReadState(ctx, address)
		// Ruling 196d item 2: an index that cannot be read at all gives the typed reason with
		// no other text (ruling 145), so the storage refusal does not follow it.
		require.EqualError(t, err, "us-central1: index-unreadable: gs://"+fixedRetryCentral+"/"+indexName)
		require.False(t, states[1].Readable, "Central index must be unknown during the outage")
		require.False(t, states[1].IndexMissing, "a denial is distinct from a missing index")
		require.True(t, states[0].Readable, "West must remain usable during the outage")
		require.Equal(t, &codegraphsched.Entry{Generation: entry.Generation, Commit: entry.Commit, RunSequence: entry.RunSequence}, states[0].Newest)
	}
	centralReason := "us-central1: index-unreadable: gs://" + fixedRetryCentral + "/" + indexName
	requireCentralReason := func(err error, step string, sequence int64) {
		t.Helper()
		requireOnlyReadReason(t, err, centralReason, "%s sequence %d during the Central outage", step, sequence)
	}
	settleDuringOutage := func(request codegraphsched.JobRequest, entry codegraphbases.Entry, centralResult string) {
		t.Helper()
		denied := deniedCentralReads.Load()
		requireCentralReason(restarted.Tick(ctx), "settle", request.RunSequence)
		require.Greater(t, deniedCentralReads.Load(), denied, "settlement must encounter the Central denial")
		var finished *time.Time
		var saved *codegraphsched.Result
		require.NoError(t, db.QueryRow(ctx, `select finished_at, result from codegraph_attempts where job_name = $1`, request.Name).Scan(&finished, &saved))
		require.NotNil(t, finished)
		require.NotNil(t, saved)
		require.Equal(t, "ok", saved.Buckets["us-west1"].Result)
		require.Equal(t, entry.Generation, saved.Buckets["us-west1"].Entry)
		require.Equal(t, centralResult, saved.Buckets["us-central1"].Result)
		require.Equal(t, chainRow{state: "ready", lastIssued: request.RunSequence}, readChain())
		require.EqualValues(t, request.RunSequence-1, managerPosts.Load(), "settlement must issue no retry POST")
		requireWestReadable(entry)
	}
	settleDuringOutage(initial, west, "unresolved")
	var issuedSeven codegraphsched.JobRequest
	for sequence := int64(3); sequence <= 8; sequence++ {
		markPush(sequence)
		denied := deniedCentralReads.Load()
		requireCentralReason(restarted.Tick(ctx), "allocate", sequence)
		require.Greater(t, deniedCentralReads.Load(), denied, "allocation or submission must encounter the Central denial")
		request := readAttempt(sequence, codegraphsched.KindUpdate, west.Generation)
		if sequence == 7 {
			issuedSeven = request
		}
		west, dir = publishWest(request)
		status, _, err := store.PublishGeneration(ctx, fixedRetryCentral, fixedRetryRepo, engine, west, dir)
		require.ErrorContains(t, err, refusal)
		require.Equal(t, "upload", status)
		finishJob(request, west, fixedRetryWest, receiptPodWest, status)
		settleDuringOutage(request, west, "upload")
		if sequence == 3 {
			require.Empty(t, restartedPorts.alerts)
			restarted, restartedPorts, registry = newScheduler()
		}
		if sequence == 4 {
			t.Log("After a routine restart, West issued and settled sequence 4 while Central denied reads")
		}
	}
	require.Empty(t, restartedPorts.alerts)
	require.Equal(t, storedCentral.RunSequence, issuedSeven.RunSequence)
	require.NotEqual(t, storedCentral.Run, issuedSeven.RunID, "the issued sequence 7 must have a different run UUID")
	require.NotEqual(t, storedCentral.Commit, issuedSeven.Target, "the issued sequence 7 must have a different target commit")
	westIndex, err := store.ReadIndexForEngine(ctx, fixedRetryWest, fixedRetryRepo, fixedRetryRepoID, engine)
	require.NoError(t, err)
	require.NotEmpty(t, westIndex.Entries)
	require.Equal(t, west.Generation, westIndex.Entries[len(westIndex.Entries)-1].Generation)
	download := t.TempDir()
	_, err = store.Download(ctx, fixedRetryWest, fixedRetryRepo, fixedRetryRepoID, hash, westIndex.Entries[len(westIndex.Entries)-1], download)
	require.NoError(t, err)
	raw, err := os.ReadFile(filepath.Join(download, "codegraph.db"))
	require.NoError(t, err)
	require.Equal(t, fixedRetryDB, string(raw))
	t.Logf("West issued through sequence %d and downloaded its latest base during %d Central denials; issued sequence 7 differs in run and target",
		readChain().lastIssued, deniedCentralReads.Load())

	require.Equal(t, originalCentral, readCentralObject(), "Central must retain the original index generation and bytes")
	markPush(9)
	postsBeforeRecovery, readsBeforeRecovery := managerPosts.Load(), centralReads.Load()
	denyCentral.Store(false)
	recoveryErr := restarted.Tick(ctx)
	require.Greater(t, centralReads.Load(), readsBeforeRecovery, "due allocation must read the recovered Central index")
	require.Equal(t, originalCentral, readCentralObject(), "scheduler must see the same Central index that proved supersession")
	persisted := readChain()
	if persisted.state != "failing" || persisted.reason != "sequence-history-lost" {
		t.Fatalf("Central sequence-history mismatch did not halt after index recovery (state=%q, last_error=%q, last_issued=%d, new_manager_posts=%d)",
			persisted.state, persisted.reason, persisted.lastIssued, managerPosts.Load()-postsBeforeRecovery)
	}
	require.EqualValues(t, 8, persisted.lastIssued, "recovery tick error: %v", recoveryErr)
	require.Equal(t, postsBeforeRecovery, managerPosts.Load(), "recovered mismatch must prevent the next manager POST")
	require.Equal(t, []string{"sequence-history-lost"}, restartedPorts.alerts)
	var westWatermark, centralWatermark int64
	require.NoError(t, db.QueryRow(ctx, `select verified_sequence from codegraph_index_watermarks
		where test and chain_id = $1 and repo = $2 and region = 'us-west1' and bucket = $3`,
		chain, fixedRetryRepo, fixedRetryWest).Scan(&westWatermark))
	require.NoError(t, db.QueryRow(ctx, `select verified_sequence from codegraph_index_watermarks
		where test and chain_id = $1 and repo = $2 and region = 'us-central1' and bucket = $3`,
		chain, fixedRetryRepo, fixedRetryCentral).Scan(&centralWatermark))
	require.EqualValues(t, 8, westWatermark)
	require.Zero(t, centralWatermark, "the failed halt write and the rejected entry must leave the empty Central watermark at zero")

	markPush(10)
	require.NoError(t, restarted.Tick(ctx))
	require.Equal(t, persisted, readChain())
	require.Equal(t, postsBeforeRecovery, managerPosts.Load(), "another push must not issue work after the halt")
	require.Equal(t, []string{"sequence-history-lost"}, restartedPorts.alerts, "reconciliation must not repeat the alert")
	scrape := httptest.NewRecorder()
	registry.Handler().ServeHTTP(scrape, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	wantGauge := fmt.Sprintf("envoy_dispatch_codegraph_chain_failing{repo=%q,engine=%q,test=\"true\"} 1", fixedRetryRepo, hash)
	require.Contains(t, strings.Split(scrape.Body.String(), "\n"), wantGauge)
}
