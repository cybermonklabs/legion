package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"cloud.google.com/go/storage"
	"github.com/sjawhar/envoy/internal/codegraphbases"
	"github.com/sjawhar/envoy/internal/dispatch/codegraphsched"
	"google.golang.org/api/option"
)

func (p *initializerReceiptPorts) ReadState(ctx context.Context, chain codegraphsched.Chain) ([2]codegraphsched.BucketState, error) {
	return p.codegraphBackend.ReadState(ctx, initializerFixtureChain(chain))
}

func (p *initializerReceiptPorts) ReadSeedReceipts(ctx context.Context, chain codegraphsched.Chain) (codegraphsched.SeedReceipts, error) {
	return p.codegraphBackend.ReadSeedReceipts(ctx, initializerFixtureChain(chain))
}

func initializerFixtureChain(chain codegraphsched.Chain) codegraphsched.Chain {
	if chain.InitializerReadback != nil && string(chain.InitializerReadback.JobManifest) == "{}" {
		chain.InitializerReadback = nil
	}
	return chain
}

func (p *initializerReceiptPorts) RunResult(ctx context.Context, request codegraphsched.JobRequest) (*codegraphsched.Result, error) {
	if string(request.JobManifest) == "{}" {
		request.JobManifest = nil
	}
	return p.codegraphBackend.RunResult(ctx, request)
}

func TestCodegraphSavedInitializerRejectsInvalidBucketSeal(t *testing.T) {
	t.Parallel()
	f := newMaintenanceReceiptRecovery(t, codegraphsched.KindInitializeIndex)
	b := f.ports.codegraphBackend
	f.setPairIndexStatus(b.config.test, http.StatusOK)
	read := func(request codegraphsched.JobRequest) ([2]codegraphsched.BucketState, error) {
		return b.ReadState(t.Context(), codegraphsched.Chain{
			ID: request.ChainID, Source: request.Source, Engine: request.Engine, InitializerReadback: &request,
		})
	}
	for _, name := range []string{"missing", "malformed", "unbound", "repository-mismatch", "ambiguous-bucket-flag"} {
		t.Run(name, func(t *testing.T) {
			request := f.request
			switch name {
			case "missing":
				request.JobManifest = nil
			case "malformed":
				request.JobManifest = json.RawMessage(`{"spec":`)
			case "unbound":
				request.JobUID = ""
			case "repository-mismatch":
				request.Source.RepositoryID++
			case "ambiguous-bucket-flag":
				job, err := b.sealedJob(request)
				if err != nil {
					t.Fatal(err)
				}
				container := &job.Spec.Template.Spec.Containers[0]
				container.Args = append(container.Args, "--test-buckets=us-central1="+receiptCenter+",us-west1="+receiptWest)
				delete(job.Annotations, codegraphJobSpecAnnotation)
				digest, err := codegraphSealedManifestHash(job)
				if err != nil {
					t.Fatal(err)
				}
				job.Annotations[codegraphJobSpecAnnotation] = digest
				request.JobManifest, err = json.Marshal(job)
				if err != nil {
					t.Fatal(err)
				}
			}
			if state, err := read(request); err == nil || state[0].Readable || state[1].Readable {
				t.Fatalf("invalid initializer seal reached readable index state: %+v, %v", state, err)
			}
			if west, central := f.buckets[receiptWest].indexReads.Load(), f.buckets[receiptCenter].indexReads.Load(); west != 0 || central != 0 {
				t.Fatalf("invalid initializer seal accessed sealed indexes: West=%d Central=%d", west, central)
			}
		})
	}
	state, err := read(f.request)
	if err != nil || !state[0].Readable || state[0].IndexMissing || !state[1].Readable || state[1].IndexMissing {
		t.Fatalf("valid initializer seal did not read both indexes: %+v, %v", state, err)
	}
}

func TestCodegraphExpiredUnboundInitializerCommitsSealedHistory(t *testing.T) {
	t.Parallel()
	f := newMaintenanceReceiptRecovery(t, codegraphsched.KindInitializeIndex)
	ctx := t.Context()
	pair := f.ports.codegraphBackend.config.test
	f.setPairIndexStatus(pair, http.StatusOK)
	now := f.clock().Add(25 * time.Hour)
	clock := func() time.Time { return now }

	updated, err := f.db.Exec(ctx, `update codegraph_attempts
		set job_created_at = null, request = jsonb_set(request, '{JobUID}', '""'::jsonb)
		where job_name = $1 and job_created_at is not null`, f.request.Name)
	if err != nil || updated.RowsAffected() != 1 {
		t.Fatalf("simulate lost create acknowledgment for %s: %v", f.request.Name, err)
	}
	f.request.JobUID = ""
	scheduler := expireInitializerJob(t, f, f.ports, clock)
	if err := scheduler.Tick(ctx); err != nil {
		t.Fatalf("fresh receipts for the expired unbound initializer did not settle: %v", err)
	}
	f.requireSettlement(t, f.readAttempt(t))
	var sequence int64
	var builds int
	requireInitializerZeroWatermarks(t, f, pair)

	source := f.request.Source
	count, err := codegraphsched.NewAdmin(f.db, clock).MarkDue(ctx, source.Repo, source.DefaultBranch, source.RepositoryID)
	if err != nil || count != 1 {
		t.Fatalf("mark the initialized chain due: count=%d, error=%v", count, err)
	}
	if err := scheduler.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	var buildName, kind string
	if err := f.db.QueryRow(ctx, `select r.run_sequence, a.job_name, r.kind, count(*) over ()
		from codegraph_runs r join codegraph_attempts a using (run_id)
		where r.test and r.chain_id = $1 and r.kind in ('full', 'update')`,
		f.request.ChainID).Scan(&sequence, &buildName, &kind, &builds); err != nil {
		t.Fatal(err)
	}
	if sequence != 1 || kind != "full" || builds != 1 || f.ports.jobs[buildName].UID == "" || len(f.ports.initializers) != 1 {
		t.Fatalf("first normal allocation after recovered initialization = %s %s sequence %d, builds=%d jobs=%v initializers=%d",
			kind, buildName, sequence, builds, f.ports.jobs, len(f.ports.initializers))
	}
}

func TestCodegraphExpiredInitializerReadsReceiptsFromSealedPairAfterConfigChange(t *testing.T) {
	t.Parallel()
	f := newMaintenanceReceiptRecovery(t, codegraphsched.KindInitializeIndex)
	backend := *f.ports.codegraphBackend
	pair := backend.config.test
	f.setPairIndexStatus(pair, http.StatusOK)
	f.setPairIndexStatus(f.replacement, http.StatusOK)
	backend.config.test = f.replacement
	ports := newMaintenanceReceiptPorts(&backend, f.ports.jobs)
	now := f.clock().Add(25 * time.Hour)
	scheduler := expireInitializerJob(t, f, ports, func() time.Time { return now })
	if err := scheduler.Tick(t.Context()); err != nil {
		t.Fatalf("expired initializer did not recover receipts from its sealed pair after configuration changed: %v", err)
	}
	f.requireSettlement(t, f.readAttempt(t))
	requireInitializerZeroWatermarks(t, f, pair)
}

func expireInitializerJob(t *testing.T, f *maintenanceReceiptRecovery, ports *maintenanceReceiptPorts, clock func() time.Time) *codegraphsched.Scheduler {
	t.Helper()
	delete(ports.jobs, f.request.Name)
	if _, err := f.db.Exec(t.Context(), `update codegraph_chains set next_gc_at = $2
		where test and chain_id = $1`, f.request.ChainID, clock().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	return codegraphsched.NewTestOnly(f.db, ports, clock)
}

func requireInitializerZeroWatermarks(t *testing.T, f *maintenanceReceiptRecovery, pair codegraphbases.BucketPair) {
	t.Helper()
	var sequence int64
	var regionalMarks, allMarks, builds int
	if err := f.db.QueryRow(t.Context(), `select c.last_run_sequence, (
		select count(*) from codegraph_index_watermarks w
		where w.test = c.test and w.chain_id = c.chain_id and w.repo = $2 and w.verified_sequence = 0
		  and w.xmin = c.xmin and ((w.region = 'us-west1' and w.bucket = $3) or (w.region = 'us-central1' and w.bucket = $4))
		), (
		select count(*) from codegraph_index_watermarks w where w.test = c.test and w.chain_id = c.chain_id
		), (
		select count(*) from codegraph_runs r
		where r.test = c.test and r.chain_id = c.chain_id and r.kind in ('full', 'update')
		)
		from codegraph_chains c where c.test and c.chain_id = $1`,
		f.request.ChainID, f.request.Source.Repo, pair["us-west1"], pair["us-central1"]).Scan(&sequence, &regionalMarks, &allMarks, &builds); err != nil {
		t.Fatal(err)
	}
	if sequence != 0 || regionalMarks != 2 || allMarks != 2 || builds != 0 {
		t.Fatalf("initializer settlement must commit only its two sealed zero watermarks before a build: sequence=%d sealed marks=%d total marks=%d builds=%d",
			sequence, regionalMarks, allMarks, builds)
	}
}

func TestCodegraphInitializerRefusesUnreceiptedEntryBetweenIndexReads(t *testing.T) {
	t.Parallel()
	t.Run("unissued entry", func(t *testing.T) {
		checkInitializerEntryBetweenIndexReads(t, false)
	})
	t.Run("authenticated seed", func(t *testing.T) {
		checkInitializerEntryBetweenIndexReads(t, true)
	})
}

func checkInitializerEntryBetweenIndexReads(t *testing.T, seeded bool) {
	t.Helper()
	f := newMaintenanceReceiptRecovery(t, codegraphsched.KindInitializeIndex)
	ctx := t.Context()
	backend := *f.ports.codegraphBackend
	sealed := backend.config.test
	f.setPairIndexStatus(sealed, http.StatusOK)
	configured := codegraphbases.BucketPair{"us-west1": receiptWest, "us-central1": f.replacement["us-central1"]}
	backend.config.test = configured

	west := f.buckets[receiptWest]
	receipt := *west.receipt.Load()
	receipt.result.Buckets = map[string]codegraphbases.BucketResult{
		"us-west1": {Result: "ok"}, "us-central1": {Result: "ok"},
	}
	west.receipt.Store(&receipt)
	f.buckets[receiptCenter].receipt.Store(nil)

	const unreceiptedGeneration = "ab2cf050-db4a-42f1-84a3-bcb0241b6609"
	run := "97d76ba6-3532-4e5b-a717-01efcab7fe7b"
	if seeded {
		run = "fixture-" + unreceiptedGeneration
	}
	seedPrefix := receiptIndexRoot + "seed-receipts/"
	seedObject := seedPrefix + unreceiptedGeneration + ".json"
	prefix := receiptIndexRoot + "generations/" + unreceiptedGeneration + "/"
	manifest := codegraphbases.ObjectRef{Object: prefix + "manifest.json", ObjectGeneration: 33, Size: 51, SHA256: receiptEngine}
	database := codegraphbases.ObjectRef{Object: prefix + "codegraph.db.zst", ObjectGeneration: 34, Size: 51, SHA256: receiptEngine}
	changed := codegraphbases.Index{
		Engine: storedCodegraphEngine(f.request.Engine),
		Entries: []codegraphbases.Entry{{
			RepositoryID: receiptRepoID, Generation: unreceiptedGeneration, Commit: receiptCommit, Tree: receiptCommit,
			Created: f.clock(), PublishedAt: f.clock(), Run: run, RunSequence: 7, Kind: "full",
			Manifest: manifest, Database: database, Raw: codegraphbases.Digest{Size: 51, SHA256: receiptEngine},
		}},
		Withdrawn: []string{}, Retired: []codegraphbases.RetiredEntry{},
	}
	var armed atomic.Bool
	var indexReads atomic.Int32
	routes := http.NewServeMux()
	for bucket, fake := range f.buckets {
		basePath := "/storage/v1/b/" + bucket + "/o"
		original := fake.handler(t, basePath)
		if bucket != receiptWest {
			routes.Handle(basePath, original)
			routes.Handle(basePath+"/", original)
			continue
		}
		readWest := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			query := r.URL.Query()
			write := func(value any) {
				w.Header().Set("Content-Type", "application/json")
				if err := json.NewEncoder(w).Encode(value); err != nil {
					t.Error(err)
				}
			}
			if seeded && armed.Load() && indexReads.Load() != 0 {
				const seedVersion = "35"
				switch {
				case r.URL.Path == basePath && query.Get("prefix") == seedPrefix:
					write(map[string]any{"items": []map[string]string{{"name": seedObject, "generation": seedVersion}}})
					return
				case r.URL.Path == basePath+"/"+seedObject && query.Get("alt") == "media" && query.Get("generation") == seedVersion:
					w.Header().Set("X-Goog-Generation", seedVersion)
					write(map[string]any{"repo": receiptRepo, "repositoryId": receiptRepoID, "engine": receiptEngine, "generation": unreceiptedGeneration})
					return
				}
			}
			if r.URL.Path == basePath+"/"+receiptIndexRoot+"index.json" && query.Get("alt") == "media" &&
				armed.Load() && indexReads.Add(1) > 1 {
				w.Header().Set("X-Goog-Generation", "32")
				write(changed)
				return
			}
			for _, ref := range []codegraphbases.ObjectRef{manifest, database} {
				if r.URL.Path != basePath+"/"+ref.Object {
					continue
				}
				generation := strconv.FormatInt(ref.ObjectGeneration, 10)
				if r.Method != http.MethodGet || r.URL.Query().Get("generation") != generation {
					t.Errorf("storage request did not name exact generation %s for %s: %s %s", generation, ref.Object, r.Method, r.URL)
					http.NotFound(w, r)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				if err := json.NewEncoder(w).Encode(map[string]string{"bucket": receiptWest, "name": ref.Object,
					"generation": generation, "size": strconv.FormatInt(ref.Size, 10)}); err != nil {
					t.Error(err)
				}
				return
			}
			original(w, r)
		})
		routes.Handle(basePath, readWest)
		routes.Handle(basePath+"/", readWest)
	}
	server := httptest.NewServer(routes)
	t.Cleanup(server.Close)
	client, err := storage.NewClient(ctx, option.WithEndpoint(server.URL+"/storage/v1/"), option.WithoutAuthentication(), storage.WithJSONReads())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	backend.store.Client = client
	configuredState, err := backend.ReadState(ctx, codegraphsched.Chain{
		ID: f.request.ChainID, Source: f.request.Source, Engine: f.request.Engine,
	})
	if err != nil || !configuredState[0].Readable || !configuredState[1].Readable || configuredState[1].Index == nil ||
		configuredState[1].Index.Bucket != configured["us-central1"] {
		t.Fatalf("alternate configured pair did not give readable indexes before the race: %+v, %v", configuredState, err)
	}
	ports := &initializerAlertPorts{maintenanceReceiptPorts: newMaintenanceReceiptPorts(&backend, f.ports.jobs)}
	scheduler := codegraphsched.NewTestOnly(f.db, ports, f.clock)
	armed.Store(true)
	err = scheduler.Tick(ctx)
	if reads := indexReads.Load(); reads < 2 {
		t.Fatalf("scheduler did not read the sealed West index before and after its change: reads=%d error=%v", reads, err)
	}
	requireOpen := func(tickErr error) (string, string) {
		t.Helper()
		a := f.readAttempt(t)
		var state, reason string
		var sequence int64
		var marks, builds int
		if err := f.db.QueryRow(ctx, `select c.state, c.last_error, c.last_run_sequence, (
			select count(*) from codegraph_index_watermarks w where w.test = c.test and w.chain_id = c.chain_id
			), (
			select count(*) from codegraph_runs r where r.test = c.test and r.chain_id = c.chain_id and r.kind in ('full', 'update')
			) from codegraph_chains c where c.test and c.chain_id = $1`, f.request.ChainID).Scan(&state, &reason, &sequence, &marks, &builds); err != nil {
			t.Fatal(err)
		}
		if a.state != "open" || a.finished || a.initialized || !a.terminal || sequence != 0 || marks != 0 || a.attempts != 1 || builds != 0 {
			t.Fatalf("index change must leave the original initializer open without a floor, watermarks or build: attempt=%+v sequence=%d marks=%d builds=%d error=%v",
				a, sequence, marks, builds, tickErr)
		}
		return state, reason
	}
	if err == nil {
		t.Fatal("initializer accepted a West index that changed after receipt verification")
	}
	state, reason := requireOpen(err)
	if !seeded {
		if state != "failing" || reason != "sequence-history-lost" || !slices.Equal(ports.alerts, []string{"sequence-history-lost"}) {
			t.Fatalf("unissued West entry must halt and alert once: state=%q reason=%q alerts=%v error=%v", state, reason, ports.alerts, err)
		}
		armed.Store(false)
		restartedPorts := &initializerAlertPorts{maintenanceReceiptPorts: newMaintenanceReceiptPorts(&backend, f.ports.jobs)}
		restarted := codegraphsched.NewTestOnly(f.db, restartedPorts, f.clock)
		state, reason = requireOpen(restarted.Tick(ctx))
		if state != "failing" || reason != "sequence-history-lost" || len(restartedPorts.alerts) != 0 {
			t.Fatalf("after restart, the restored index must keep the halt without another alert: state=%q reason=%q alerts=%v",
				state, reason, restartedPorts.alerts)
		}
		return
	}
	if !strings.Contains(err.Error(), "initializer index changed after receipt verification") || state != "ready" || reason != "" || len(ports.alerts) != 0 {
		t.Fatalf("authenticated seed must block settlement without a halt or alert: state=%q reason=%q alerts=%v error=%v",
			state, reason, ports.alerts, err)
	}

	armed.Store(false)
	if err := scheduler.Tick(ctx); err != nil {
		t.Fatalf("restoring only the sealed West index did not settle the original attempt: %v", err)
	}
	a := f.readAttempt(t)
	if a.state != "done" || a.outcome != "ok" || a.runOutcome != "ok" || !a.finished || !a.terminal ||
		!a.initialized || a.attempts != 1 || a.result == nil || len(a.result.Receipts) != 1 ||
		a.result.Receipts[f.proofs[0]] != 17 || len(a.result.Pods) != 1 || a.result.Pods[0] != receiptPodWest {
		t.Fatalf("restoration did not settle the original initializer from its unchanged pod receipt: %+v result=%+v", a, a.result)
	}
	requireInitializerZeroWatermarks(t, f, sealed)
}

type initializerAlertPorts struct {
	*maintenanceReceiptPorts
	alerts []string
}

func (p *initializerAlertPorts) ObserveFailure(chain codegraphsched.Chain, reason string) {
	p.alerts = append(p.alerts, reason)
	p.maintenanceReceiptPorts.ObserveFailure(chain, reason)
}
