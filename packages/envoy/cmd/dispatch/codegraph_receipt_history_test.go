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
func TestCodegraphReceiptSequenceHistory(t *testing.T) {
	for _, tc := range []struct {
		name                             string
		attemptSequence, centralSequence int64
		wantHalt                         bool
	}{
		{"central-ahead", 2, 7, true},
		{"central-at-last-issued", 1, 2, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			db := storetest.Open(t).Pool
			now := time.Unix(1000000, 0).UTC()
			clock := func() time.Time { return now }
			engineJSON := json.RawMessage(fixedRetryJSON)
			hash, err := codegraphbases.ManifestEngineHash(engineJSON)
			require.NoError(t, err)
			engine := codegraphbases.Engine{Hash: hash, Release: fixedRetryRelease, Settings: map[string]string{}}
			indexName, err := codegraphbases.IndexObjectName(fixedRetryRepo, fixedRetryRepoID, hash)
			require.NoError(t, err)

			objects := &fixedRetryStorage{objects: make(map[[2]string]fixedRetryObject)}
			jobs := &fixedRetryJobs{jobs: make(map[string]batchv1.Job)}
			var limitCentralReads, newHead atomic.Bool
			var centralReads, deniedCentralReads, buildPosts atomic.Int32
			type haltAtDenial struct {
				reason string
				err    error
			}
			firstDenial := make(chan haltAtDenial, 1)
			var chain string
			mux := http.NewServeMux()
			centralIndex := "/storage/v1/b/" + fixedRetryCentral + "/o/" + indexName
			mux.HandleFunc("/storage/v1/", func(w http.ResponseWriter, r *http.Request) {
				if limitCentralReads.Load() && r.Method == http.MethodGet && r.URL.Path == centralIndex && r.URL.Query().Get("alt") == "media" {
					if centralReads.Add(1) > 1 {
						if deniedCentralReads.Add(1) == 1 {
							var observed haltAtDenial
							observed.err = db.QueryRow(r.Context(), `select last_error from codegraph_chains
								where test and chain_id = $1`, chain).Scan(&observed.reason)
							firstDenial <- observed
						}
						fixedRetryReply(w, http.StatusForbidden, map[string]any{"error": map[string]any{
							"code": http.StatusForbidden, "message": "fixture refused Central index media",
						}})
						return
					}
				}
				objects.ServeHTTP(w, r)
			})
			mux.Handle("/upload/storage/v1/", objects)
			const jobsPath = "/apis/batch/v1/namespaces/fixture-builds/jobs"
			mux.HandleFunc(jobsPath, func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPost {
					buildPosts.Add(1)
				}
				jobs.ServeHTTP(w, r)
			})
			mux.Handle(jobsPath+"/", jobs)
			nextCommit := strings.Repeat("c", 40)
			mux.HandleFunc("GET /repos/example/fixed-target", func(w http.ResponseWriter, r *http.Request) {
				fixedRetryReply(w, http.StatusOK, map[string]any{"id": fixedRetryRepoID, "full_name": "example/fixed-target", "default_branch": "main"})
			})
			mux.HandleFunc("GET /repos/example/fixed-target/git/ref/heads/main", func(w http.ResponseWriter, r *http.Request) {
				commit := receiptCommit
				if newHead.Load() {
					commit = nextCommit
				}
				fixedRetryReply(w, http.StatusOK, map[string]any{"ref": "refs/heads/main", "object": map[string]string{"sha": commit}})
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
				test: buckets, production: codegraphbases.BucketPair{"us-west1": "fixture-history-prod-west", "us-central1": "fixture-history-prod-central"},
			}
			newBackend := func(registry *metrics.Registry) *codegraphBackend {
				return &codegraphBackend{
					jobs: manager.Jobs(config.namespace), store: store, github: gitHub, githubURL: server.URL,
					metrics: newCodegraphMetrics(registry), config: config,
				}
			}
			requireAlert := func(registry *metrics.Registry, want int) {
				t.Helper()
				scrape := httptest.NewRecorder()
				registry.Handler().ServeHTTP(scrape, httptest.NewRequest(http.MethodGet, "/metrics", nil))
				wantLine := fmt.Sprintf("envoy_dispatch_codegraph_chain_failing{repo=%q,engine=%q,test=\"true\"} %d", fixedRetryRepo, hash, want)
				require.Contains(t, strings.Split(scrape.Body.String(), "\n"), wantLine)
			}

			_, err = db.Exec(ctx, `insert into codegraph_sources (test, repository_id, repo, default_branch) values (true, $1, $2, 'main')`, fixedRetryRepoID, fixedRetryRepo)
			require.NoError(t, err)
			_, err = db.Exec(ctx, `insert into codegraph_engines (test, hash, release, archive_sha256, engine_json, settings, state)
				values (true, $1, $2, $1, $3, '{}', 'active')`, hash, engine.Release, fixedRetryJSON)
			require.NoError(t, err)
			require.NoError(t, db.QueryRow(ctx, `insert into codegraph_chains (test, repository_id, engine_hash, last_run_sequence, next_gc_at)
				values (true, $1, $2, $3, $4) returning chain_id::text`, fixedRetryRepoID, hash, tc.attemptSequence-1, now.Add(time.Hour)).Scan(&chain))
			readAttempt := func(sequence int64) codegraphsched.JobRequest {
				t.Helper()
				var request codegraphsched.JobRequest
				require.NoError(t, db.QueryRow(ctx, `select a.request from codegraph_attempts a join codegraph_runs r using (run_id)
					where r.test and r.chain_id = $1 and r.run_sequence = $2 and a.job_created_at is not null`, chain, sequence).Scan(&request))
				require.Equal(t, sequence, request.RunSequence)
				require.NotEmpty(t, request.JobUID)
				require.Equal(t, request.JobUID, string(jobs.get(request.Name).UID))
				return request
			}
			type chainRow struct {
				state, reason string
				lastIssued    int64
				pushDue       bool
			}
			readChain := func() chainRow {
				t.Helper()
				var row chainRow
				require.NoError(t, db.QueryRow(ctx, `select state, last_error, last_run_sequence, due_version > covered_version
					from codegraph_chains where test and chain_id = $1`, chain).Scan(&row.state, &row.reason, &row.lastIssued, &row.pushDue))
				return row
			}
			registry := metrics.New()
			ports := &receiptHistoryPorts{codegraphBackend: newBackend(registry)}
			scheduler := codegraphsched.NewTestOnly(db, ports, clock)
			require.NoError(t, scheduler.Tick(ctx))
			request := readAttempt(tc.attemptSequence)
			require.Equal(t, codegraphsched.KindFull, request.Kind)
			require.Equal(t, receiptCommit, request.Target)
			require.Equal(t, chainRow{state: "ready", lastIssued: tc.attemptSequence}, readChain())
			requireAlert(registry, 0)
			require.EqualValues(t, 1, buildPosts.Load(), "initial manager build POSTs")

			if tc.attemptSequence == 1 {
				issued := codegraphsched.JobRequest{
					RunID: receiptRun, RunSequence: 2, Target: nextCommit, Kind: codegraphsched.KindFull,
					Test: true, ChainID: chain, Source: request.Source, Engine: request.Engine,
				}
				updated, err := db.Exec(ctx, `with issued as (
					insert into codegraph_runs (run_id, test, chain_id, work_key, run_sequence, kind, request,
						created_at, next_attempt_at, finished_at, state, outcome)
					values ($2, true, $1, 'build:' || $1::uuid::text, 2, 'full', $3, $4, $4, $4, 'done', 'ok')
				)
				update codegraph_chains set last_run_sequence = 2 where test and chain_id = $1`, chain, receiptRun, issued, now)
				require.NoError(t, err)
				require.EqualValues(t, 1, updated.RowsAffected())
			}
			central := codegraphbases.Entry{
				RepositoryID: fixedRetryRepoID, Generation: receiptGenCenter, Commit: nextCommit, Tree: nextCommit,
				Created: now, Run: receiptRun, RunSequence: tc.centralSequence, Kind: string(codegraphsched.KindFull),
			}
			west := codegraphbases.Entry{
				RepositoryID: fixedRetryRepoID, Generation: receiptGenWest, Commit: request.Target, Tree: request.Target,
				Created: now, Run: request.RunID, RunSequence: request.RunSequence, Kind: string(request.Kind),
			}
			centralDir := writeReceiptHistoryGeneration(t, central)
			centralStatus, _, err := store.PublishGeneration(ctx, fixedRetryCentral, fixedRetryRepo, engine, central, centralDir)
			require.NoError(t, err)
			require.Equal(t, "ok", centralStatus)
			westDir := writeReceiptHistoryGeneration(t, west)
			westStatus, sealedWest, err := store.PublishGeneration(ctx, fixedRetryWest, fixedRetryRepo, engine, west, westDir)
			require.NoError(t, err)
			require.Equal(t, "ok", westStatus)
			lateStatus, lateEntry, err := store.PublishGeneration(ctx, fixedRetryCentral, fixedRetryRepo, engine, west, westDir)
			require.NoError(t, err)
			require.Equal(t, "superseded", lateStatus)
			require.Empty(t, lateEntry.Generation)
			require.NoError(t, store.WriteRunResult(ctx, fixedRetryCentral, fixedRetryRepo, hash, codegraphbases.RunResult{
				RepositoryID: fixedRetryRepoID, Job: request.Name, Attempt: request.Attempt,
				PodUID: receiptPodCenter, Generation: west.Generation, Cluster: "fixture-central",
				KubernetesServiceAccount: config.namespace + "/" + config.serviceAccount, GoogleAccount: config.googleAccount,
				Buckets: map[string]codegraphbases.BucketResult{
					"us-west1":    {Result: westStatus, Entry: sealedWest.Generation},
					"us-central1": {Result: lateStatus, Entry: lateEntry.Generation},
				},
			}))
			jobs.finish(request.Name, batchv1.JobComplete)
			newHead.Store(true)
			marked, err := codegraphsched.NewAdmin(db, clock).MarkDue(ctx, fixedRetryRepo, "main", fixedRetryRepoID)
			require.NoError(t, err)
			require.EqualValues(t, 1, marked)
			require.Equal(t, chainRow{state: "ready", lastIssued: 2, pushDue: true}, readChain())

			limitCentralReads.Store(true)
			tickErr := scheduler.Tick(ctx)
			require.EqualValues(t, 1, centralReads.Load()-deniedCentralReads.Load(), "Central index media reads allowed during settlement")
			if deniedCentralReads.Load() == 0 {
				require.Equal(t, "sequence-history-lost", readChain().reason, "settlement must reach the denied read or already have persisted the halt")
				state, err := ports.ReadState(ctx, codegraphsched.Chain{ID: chain, Source: request.Source, Engine: request.Engine})
				// Ruling 196d item 2: the typed reason alone, with no storage refusal after it.
				require.EqualError(t, err, "us-central1: index-unreadable: gs://"+fixedRetryCentral+"/"+indexName)
				require.True(t, state[0].Readable, "West should still be readable after the halt")
				require.False(t, state[1].Readable, "Central should refuse subsequent reads")
				require.Positive(t, deniedCentralReads.Load())
			}
			select {
			case observed := <-firstDenial:
				require.NoError(t, observed.err, "read the chain row before returning the first Central denial")
				reason := ""
				if tc.wantHalt {
					reason = "sequence-history-lost"
				}
				require.Equal(t, reason, observed.reason, "persisted chain halt at the first denied Central read")
			default:
				t.Fatal("fixture never observed the chain row at a denied Central read")
			}
			require.NotNil(t, ports.result, "terminal attempt made no verified receipt available to the scheduler: %v", tickErr)
			centralReceipt := ports.result.Buckets["us-central1"]
			require.Equal(t, "superseded", centralReceipt.Result, "Central receipt join: %+v", centralReceipt)
			require.Equal(t, receiptGenCenter, centralReceipt.Entry)
			object, err := codegraphbases.RunResultObjectName(fixedRetryRepo, fixedRetryRepoID, hash, request.Name, receiptPodCenter)
			require.NoError(t, err)
			require.Equal(t, "gs://"+fixedRetryCentral+"/"+object, centralReceipt.Receipt)
			require.Positive(t, ports.result.Receipts[centralReceipt.Receipt])
			require.Equal(t, "ok", ports.result.Buckets["us-west1"].Result)

			if !tc.wantHalt {
				requireOnlyReadReason(t, tickErr, "us-central1: index-unreadable: gs://"+fixedRetryCentral+"/"+indexName)
				var watermark int64
				require.NoError(t, db.QueryRow(ctx, `select verified_sequence from codegraph_index_watermarks
					where test and chain_id = $1 and repo = $2 and region = 'us-central1' and bucket = $3`,
					chain, fixedRetryRepo, fixedRetryCentral).Scan(&watermark))
				require.EqualValues(t, 2, watermark, "the only successful Central read verified its issued run")
				require.Equal(t, chainRow{state: "ready", lastIssued: 3}, readChain())
				requireAlert(registry, 0)
				require.Empty(t, ports.alerts)
				require.EqualValues(t, 2, buildPosts.Load(), "West should allow one new build POST")
				next := readAttempt(3)
				require.Equal(t, codegraphsched.KindUpdate, next.Kind)
				require.Equal(t, nextCommit, next.Target)
				require.Equal(t, receiptGenWest, next.Predecessor)
				return
			}

			beforeRestart := readChain()
			restartedRegistry := metrics.New()
			restartedPorts := &receiptHistoryPorts{codegraphBackend: newBackend(restartedRegistry)}
			restarted := codegraphsched.NewTestOnly(db, restartedPorts, clock)
			restartErr := restarted.Tick(ctx)
			persisted := readChain()
			if persisted.state != "failing" || persisted.reason != "sequence-history-lost" {
				t.Fatalf("verified Central receipt did not persist a sequence-history-lost halt after restart (state=%q, last_error=%q, last_issued=%d, new_build_posts=%d)",
					persisted.state, persisted.reason, persisted.lastIssued, buildPosts.Load()-1)
			}
			want := chainRow{state: "failing", reason: "sequence-history-lost", lastIssued: 2, pushDue: true}
			require.Equal(t, want, beforeRestart, "settlement tick error: %v", tickErr)
			require.Equal(t, want, persisted, "restart tick error: %v", restartErr)
			require.EqualValues(t, 1, buildPosts.Load(), "halt should prevent all build POSTs after the initial attempt")
			requireAlert(registry, 1)
			requireAlert(restartedRegistry, 1)
			require.Equal(t, []string{"sequence-history-lost"}, ports.alerts)
			require.Empty(t, restartedPorts.alerts, "reconciliation must not repeat the original alert")
		})
	}
}

type receiptHistoryPorts struct {
	*codegraphBackend
	result *codegraphsched.Result
	alerts []string
}

func (p *receiptHistoryPorts) RunResult(ctx context.Context, request codegraphsched.JobRequest) (*codegraphsched.Result, error) {
	result, err := p.codegraphBackend.RunResult(ctx, request)
	p.result = result
	return result, err
}

func (p *receiptHistoryPorts) ObserveFailure(chain codegraphsched.Chain, reason string) {
	p.alerts = append(p.alerts, reason)
	p.codegraphBackend.ObserveFailure(chain, reason)
}

func writeReceiptHistoryGeneration(t *testing.T, entry codegraphbases.Entry) string {
	t.Helper()
	dir := t.TempDir()
	manifest, err := json.Marshal(codegraphbases.Manifest{
		Repo: fixedRetryRepo, RepositoryID: entry.RepositoryID, Generation: entry.Generation,
		Parent: entry.Parent, Commit: entry.Commit, Tree: entry.Tree, Engine: json.RawMessage(fixedRetryJSON),
		ResolutionInputs: json.RawMessage(`[]`), Files: []codegraphbases.ManifestFile{},
	})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "manifest.json"), manifest, 0600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "codegraph.db"), []byte(fixedRetryDB), 0600))
	return dir
}
