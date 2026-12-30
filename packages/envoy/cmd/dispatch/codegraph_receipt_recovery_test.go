package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"cloud.google.com/go/storage"
	"github.com/sjawhar/envoy/internal/codegraphbases"
	"github.com/sjawhar/envoy/internal/codegraphbases/builder"
	"github.com/sjawhar/envoy/internal/dispatch/codegraphsched"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"google.golang.org/api/option"
)

func TestCodegraphMaintenanceRetainsWestWhenCentralReceiptListingRefuses(t *testing.T) {
	t.Parallel()
	for _, kind := range []codegraphsched.JobKind{codegraphsched.KindInitializeIndex, codegraphsched.KindRetire} {
		t.Run(string(kind), func(t *testing.T) {
			f := newMaintenanceReceiptRecovery(t, kind)
			f.buckets[receiptCenter].indexStatus.Store(http.StatusOK)
			f.buckets[receiptCenter].refuseList.Store(true)
			f.buckets[receiptWest].indexReads.Store(0)

			result, err := f.ports.codegraphBackend.RunResult(t.Context(), f.request)
			if f.buckets[receiptCenter].refusedLists.Load() == 0 {
				t.Fatal("fixture did not refuse the Central receipt listing")
			}
			if result == nil {
				t.Errorf("Central receipt listing refusal discarded West's verified result: %v", err)
			} else if west, central := result.Buckets["us-west1"], result.Buckets["us-central1"]; west.Result != "ok" ||
				west.Receipt != f.proofs[0] || central.Result != "unresolved" ||
				!reflect.DeepEqual(result.Receipts, map[string]int64{f.proofs[0]: 17}) ||
				!reflect.DeepEqual(result.Pods, []string{receiptPodWest}) || f.buckets[receiptWest].indexReads.Load() == 0 {
				t.Errorf("Central receipt listing refusal obscured regional evidence: result=%+v error=%v", result, err)
			}

			tickErr := f.scheduler.Tick(t.Context())
			open := f.readAttempt(t)
			if open.state != "open" || open.finished || !open.terminal || open.initialized || open.retired || open.attempts != 1 {
				t.Fatalf("partial receipt evidence closed or replaced the maintenance attempt: %+v, tick error=%v", open, tickErr)
			}

			f.buckets[receiptCenter].refuseList.Store(false)
			if err := f.scheduler.Tick(t.Context()); err != nil {
				t.Fatalf("restoring Central's listing did not settle the maintenance attempt: %v", err)
			}
			f.requireSettlement(t, f.readAttempt(t))
		})
	}
}

func TestCodegraphSavedInitializerReadbackUsesSealedBuckets(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"only-configured-pair-readable", "only-sealed-pair-readable", "matching-pair"} {
		t.Run(name, func(t *testing.T) {
			f := newMaintenanceReceiptRecovery(t, codegraphsched.KindInitializeIndex)
			ctx := t.Context()
			origin := f.ports.codegraphBackend
			f.buckets[receiptCenter].indexStatus.Store(http.StatusOK)
			for _, bucket := range origin.config.test {
				if _, err := origin.store.ReadIndexForEngine(ctx, bucket, receiptRepo, receiptRepoID, storedCodegraphEngine(f.request.Engine)); err != nil {
					t.Fatalf("sealed bucket %s did not have a strict index before the receipt: %v", bucket, err)
				}
			}
			f.buckets[receiptCenter].indexStatus.Store(http.StatusNotFound)
			if err := f.scheduler.Tick(ctx); err == nil || !strings.Contains(err.Error(), "awaiting initializer index readback") {
				t.Fatalf("fixture did not wait for the missing Central index: %v", err)
			}
			pending := f.readAttempt(t)
			if pending.state != "open" || pending.outcome != "initializer-readback" || pending.finished || !pending.terminal ||
				pending.initialized || pending.attempts != 1 || pending.result == nil ||
				pending.result.Buckets["us-west1"].Result != "ok" || pending.result.Buckets["us-west1"].Receipt != f.proofs[0] ||
				pending.result.Buckets["us-central1"].Result != "unresolved" || pending.result.Buckets["us-central1"].Receipt != f.proofs[1] ||
				!reflect.DeepEqual(pending.result.Receipts, f.receipts()) {
				t.Fatalf("fixture did not durably save the original initializer receipts: %+v, result=%+v", pending, pending.result)
			}

			for _, bucket := range f.buckets {
				bucket.receipt.Store(nil)
				bucket.refuseList.Store(true)
			}
			delete(f.ports.jobs, f.request.Name)
			configured := *origin
			if name != "matching-pair" {
				configured.config.test = f.replacement
			}
			restarted := codegraphsched.NewTestOnly(f.db, newMaintenanceReceiptPorts(&configured, f.ports.jobs), f.clock)
			if name == "only-configured-pair-readable" {
				f.setPairIndexStatus(origin.config.test, http.StatusForbidden)
				f.setPairIndexStatus(f.replacement, http.StatusOK)
				tickErr := restarted.Tick(ctx)
				if attempt := f.readAttempt(t); !reflect.DeepEqual(attempt, pending) {
					t.Fatalf("configured pair B changed the pending attempt sealed for unreadable pair A: %+v, tick error=%v", attempt, tickErr)
				}
			}
			if name == "only-sealed-pair-readable" {
				f.setPairIndexStatus(origin.config.test, http.StatusOK)
				f.setPairIndexStatus(f.replacement, http.StatusForbidden)
				for _, bucket := range origin.config.test {
					f.buckets[bucket].wrongRelease.Store(true)
					tickErr := restarted.Tick(ctx)
					if attempt := f.readAttempt(t); !reflect.DeepEqual(attempt, pending) {
						t.Fatalf("saved initializer settled with a wrong-engine index in %s: %+v, tick error=%v", bucket, attempt, tickErr)
					}
					f.buckets[bucket].wrongRelease.Store(false)
				}
			}

			f.setPairIndexStatus(origin.config.test, http.StatusOK)
			f.setPairIndexStatus(f.replacement, http.StatusForbidden)
			tickErr := restarted.Tick(ctx)
			settled := f.readAttempt(t)
			if tickErr != nil || settled.state != "done" || !settled.finished || !settled.initialized {
				t.Fatalf("strict reads from sealed pair A did not settle the original initializer: %+v, tick error=%v", settled, tickErr)
			}
			f.requireSettlement(t, settled)
			if f.buckets[receiptWest].indexReads.Load() == 0 || f.buckets[receiptCenter].indexReads.Load() == 0 {
				t.Fatalf("initializer settled without reading both sealed indexes: West reads=%d Central reads=%d",
					f.buckets[receiptWest].indexReads.Load(), f.buckets[receiptCenter].indexReads.Load())
			}
		})
	}
}

type maintenanceReceiptPorts struct {
	*initializerReceiptPorts
}

func newMaintenanceReceiptPorts(backend *codegraphBackend, jobs map[string]codegraphsched.Job) *maintenanceReceiptPorts {
	return &maintenanceReceiptPorts{&initializerReceiptPorts{codegraphBackend: backend, jobs: jobs}}
}

func (p *maintenanceReceiptPorts) RenderJob(request codegraphsched.JobRequest) (json.RawMessage, error) {
	switch request.Kind {
	case codegraphsched.KindInitializeIndex, codegraphsched.KindRetire:
		return p.codegraphBackend.RenderJob(request)
	default:
		return p.initializerReceiptPorts.RenderJob(request)
	}
}

type maintenanceReceiptRecovery struct {
	db          codegraphsched.DB
	ports       *maintenanceReceiptPorts
	scheduler   *codegraphsched.Scheduler
	clock       func() time.Time
	request     codegraphsched.JobRequest
	proofs      [2]string
	buckets     map[string]*maintenanceReceiptBucket
	replacement codegraphbases.BucketPair
}

func newMaintenanceReceiptRecovery(t *testing.T, kind codegraphsched.JobKind) *maintenanceReceiptRecovery {
	t.Helper()
	ctx := t.Context()
	f := &maintenanceReceiptRecovery{
		db:          storetest.Open(t).Pool,
		clock:       func() time.Time { return time.Unix(1000000, 0).UTC() },
		buckets:     make(map[string]*maintenanceReceiptBucket),
		replacement: codegraphbases.BucketPair{"us-west1": "proof-replacement-west", "us-central1": "proof-replacement-central"},
	}
	config := codegraphConfig{
		namespace: "proof-builds", serviceAccount: "proof-builder", googleAccount: "proof@example.iam.gserviceaccount.com",
		image: "example.test/builder:fixture", queue: "example", spotClass: "example-spot", onDemandClass: "example-full",
		test:       codegraphbases.BucketPair{"us-west1": receiptWest, "us-central1": receiptCenter},
		production: codegraphbases.BucketPair{"us-west1": "proof-prod-west", "us-central1": "proof-prod-central"},
	}
	var err error
	config.diskProfiles, err = codegraphsched.ParseDiskProfiles(fixtureDiskProfilesJSON(receiptRepoID, receiptEngine, config.spotClass, config.onDemandClass, kind))
	if err != nil {
		t.Fatal(err)
	}
	routes := http.NewServeMux()
	for _, pair := range []codegraphbases.BucketPair{config.test, f.replacement} {
		for _, region := range codegraphRegions {
			name := pair[region]
			bucket := &maintenanceReceiptBucket{}
			bucket.indexStatus.Store(http.StatusOK)
			f.buckets[name] = bucket
			path := "/storage/v1/b/" + name + "/o"
			handler := bucket.handler(t, path)
			routes.Handle(path, handler)
			routes.Handle(path+"/", handler)
		}
	}
	server := httptest.NewServer(routes)
	t.Cleanup(server.Close)
	client, err := storage.NewClient(ctx, option.WithEndpoint(server.URL+"/storage/v1/"), option.WithoutAuthentication(), storage.WithJSONReads())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	backend := &codegraphBackend{store: codegraphbases.Store{Client: client}, config: config, metrics: &codegraphMetrics{}}
	if kind == codegraphsched.KindInitializeIndex {
		f.buckets[receiptCenter].indexStatus.Store(http.StatusNotFound)
	}
	fixture := receiptRequest()
	fixture.Source.Test, fixture.Source.Enabled, fixture.Source.DefaultBranch = true, true, "main"
	fixture.Engine.Test, fixture.Engine.JSON, fixture.Engine.ArchiveSHA256 = true, json.RawMessage(`{}`), receiptEngine
	admin := codegraphsched.NewAdmin(f.db, f.clock)
	if err := admin.AddEngine(ctx, fixture.Engine); err != nil {
		t.Fatal(err)
	}
	if err := admin.AddSource(ctx, fixture.Source); err != nil {
		t.Fatal(err)
	}
	if kind == codegraphsched.KindRetire {
		if err := admin.RetireEngine(ctx, fixture.Engine.Hash, true); err != nil {
			t.Fatal(err)
		}
	}
	f.ports = newMaintenanceReceiptPorts(backend, make(map[string]codegraphsched.Job))
	f.scheduler = codegraphsched.NewTestOnly(f.db, f.ports, f.clock)
	if err := f.scheduler.Tick(ctx); err != nil {
		t.Fatalf("schedule %s fixture: %v", kind, err)
	}
	if err := f.db.QueryRow(ctx, `select a.request from codegraph_attempts a join codegraph_runs r using (run_id)
		where r.test and r.kind = $1`, kind).Scan(&f.request); err != nil {
		t.Fatal(err)
	}
	job, err := backend.sealedJob(f.request)
	if err != nil || f.request.JobUID == "" || f.request.JobUID != f.ports.jobs[f.request.Name].UID {
		t.Fatalf("fixture did not persist the rendered maintenance Job and its UID: %v", err)
	}
	args := job.Spec.Template.Spec.Containers[0].Args
	var input builder.Request
	if len(args) < 4 || args[2] != "--request" || json.Unmarshal([]byte(args[3]), &input) != nil ||
		!reflect.DeepEqual(input.Buckets, config.test) || input.Run != f.request.RunID {
		t.Fatalf("durable builder request did not seal the original bucket pair: %v", args)
	}
	updated, err := f.db.Exec(ctx, `update codegraph_chains set covered_version = due_version where test and chain_id = $1`, f.request.ChainID)
	if err != nil || updated.RowsAffected() != 1 {
		t.Fatalf("fixture could not suppress unrelated build scheduling: %v", err)
	}
	regions := [...]string{"us-west1", "us-central1"}
	for i, region := range regions {
		pod := [2]string{receiptPodWest, receiptPodCenter}[i]
		object, err := codegraphbases.RunResultObjectName(receiptRepo, receiptRepoID, receiptEngine, f.request.Name, pod)
		if err != nil {
			t.Fatal(err)
		}
		bucket := config.test[region]
		f.proofs[i] = "gs://" + bucket + "/" + object
		f.buckets[bucket].receipt.Store(&maintenanceReceiptObject{
			name: object, generation: [2]string{"17", "23"}[i],
			result: codegraphbases.RunResult{
				RepositoryID: receiptRepoID, Job: f.request.Name, Attempt: f.request.Attempt, PodUID: pod,
				Generation: [2]string{receiptGenWest, receiptGenCenter}[i], Cluster: "proof-worker",
				KubernetesServiceAccount: "proof-builds/proof-builder", GoogleAccount: "proof@example.iam.gserviceaccount.com",
				Buckets: map[string]codegraphbases.BucketResult{
					region:       {Result: "ok"},
					regions[1-i]: {Result: "upload"},
				},
				Phases: []codegraphbases.RunPhase{},
			},
		})
	}
	f.ports.jobs[f.request.Name] = codegraphsched.Job{UID: f.request.JobUID, Finished: true}
	return f
}

func (f *maintenanceReceiptRecovery) receipts() map[string]int64 {
	return map[string]int64{f.proofs[0]: 17, f.proofs[1]: 23}
}

func (f *maintenanceReceiptRecovery) setPairIndexStatus(pair codegraphbases.BucketPair, status int) {
	for _, name := range pair {
		f.buckets[name].indexStatus.Store(int32(status))
		f.buckets[name].indexReads.Store(0)
	}
}

type maintenanceReceiptAttempt struct {
	uid, outcome, state, runOutcome          string
	finished, terminal, initialized, retired bool
	attempts                                 int
	result                                   *codegraphsched.Result
}

func (f *maintenanceReceiptRecovery) readAttempt(t *testing.T) maintenanceReceiptAttempt {
	t.Helper()
	terminalField := "InitializerTerminalVerified"
	if f.request.Kind == codegraphsched.KindRetire {
		terminalField = "RetirementTerminalVerified"
	}
	var a maintenanceReceiptAttempt
	var sameManifest bool
	if err := f.db.QueryRow(t.Context(), `select a.request->>'JobUID', a.request->'JobManifest' = $4::jsonb, a.outcome, r.state, r.outcome,
		a.finished_at is not null, coalesce(a.request->>$3::text = 'true', false), c.indexes_initialized_at is not null,
		c.retired_at is not null, (select count(*) from codegraph_attempts other join codegraph_runs runs using (run_id)
			where runs.test = r.test and runs.chain_id = r.chain_id and runs.kind = r.kind), a.result
		from codegraph_attempts a join codegraph_runs r using (run_id) join codegraph_chains c using (test, chain_id)
		where a.job_name = $1 and r.run_id = $2`, f.request.Name, f.request.RunID, terminalField, string(f.request.JobManifest)).
		Scan(&a.uid, &sameManifest, &a.outcome, &a.state, &a.runOutcome, &a.finished, &a.terminal, &a.initialized, &a.retired, &a.attempts, &a.result); err != nil {
		t.Fatal(err)
	}
	if !sameManifest || a.uid != f.request.JobUID {
		t.Fatalf("original attempt lost its sealed manifest or Job UID: manifest matches=%t, UID=%q", sameManifest, a.uid)
	}
	return a
}

func (f *maintenanceReceiptRecovery) requireSettlement(t *testing.T, a maintenanceReceiptAttempt) {
	t.Helper()
	if a.attempts != 1 ||
		a.state != "done" || a.outcome != "ok" || a.runOutcome != "ok" || !a.finished || !a.terminal ||
		a.initialized != (f.request.Kind == codegraphsched.KindInitializeIndex) || a.retired != (f.request.Kind == codegraphsched.KindRetire) {
		t.Fatalf("did not settle the exact sealed maintenance attempt: %+v", a)
	}
	wantBuckets := map[string]codegraphsched.BucketResult{
		"us-west1":    {Result: "ok", Receipt: f.proofs[0]},
		"us-central1": {Result: "ok", Receipt: f.proofs[1]},
	}
	if a.result == nil || a.result.Outcome != "" || !reflect.DeepEqual(a.result.Buckets, wantBuckets) ||
		!reflect.DeepEqual(a.result.Receipts, f.receipts()) || !reflect.DeepEqual(a.result.Pods, []string{receiptPodCenter, receiptPodWest}) {
		t.Fatalf("settlement lost the exact regional receipts: %+v", a.result)
	}
}

type maintenanceReceiptObject struct {
	name, generation string
	result           codegraphbases.RunResult
}

type maintenanceReceiptBucket struct {
	indexStatus  atomic.Int32
	indexReads   atomic.Int32
	wrongRelease atomic.Bool
	refuseList   atomic.Bool
	refusedLists atomic.Int32
	receipt      atomic.Pointer[maintenanceReceiptObject]
}

func (b *maintenanceReceiptBucket) handler(t *testing.T, prefix string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		path, _ := strings.CutPrefix(r.URL.Path, prefix)
		query := r.URL.Query()
		write := func(value any) {
			if err := json.NewEncoder(w).Encode(value); err != nil {
				t.Error(err)
			}
		}
		refuse := func(status int, message string) {
			w.WriteHeader(status)
			write(map[string]any{"error": map[string]any{"code": status, "message": message}})
		}
		receipt := b.receipt.Load()
		switch {
		case r.Method != http.MethodGet:
			t.Errorf("unexpected storage method: %s %s", r.Method, r.URL)
			http.NotFound(w, r)
		case path == "/v1/bucket-role.json" && query.Get("alt") == "media":
			write(map[string]string{"role": "test"})
		case path == "/"+receiptIndexRoot+"index.json" && query.Get("alt") == "media":
			b.indexReads.Add(1)
			if status := int(b.indexStatus.Load()); status != http.StatusOK {
				refuse(status, "fixture index unavailable")
				return
			}
			release := "v1.2.3"
			if b.wrongRelease.Load() {
				release = "v9.9.9"
			}
			w.Header().Set("X-Goog-Generation", "31")
			write(codegraphbases.Index{
				Engine:  codegraphbases.Engine{Hash: receiptEngine, Release: release, Settings: map[string]string{}},
				Entries: []codegraphbases.Entry{}, Withdrawn: []string{}, Retired: []codegraphbases.RetiredEntry{},
			})
		case path == "" && (query.Get("prefix") == receiptIndexRoot+"seed-receipts/" || query.Get("prefix") == receiptIndexRoot+"generations/"):
			write(map[string]any{"items": []any{}})
		case path == "" && strings.HasPrefix(query.Get("prefix"), "runs/v1/"):
			if b.refuseList.Load() {
				b.refusedLists.Add(1)
				refuse(http.StatusForbidden, "fixture receipt listing refused")
				return
			}
			items := []map[string]string{}
			if receipt != nil && query.Get("prefix") == strings.TrimSuffix(receipt.name, receipt.result.PodUID+".json") {
				items = append(items, map[string]string{"name": receipt.name, "generation": receipt.generation})
			}
			write(map[string]any{"items": items})
		case receipt != nil && path == "/"+receipt.name && query.Get("alt") == "media" && query.Get("generation") == receipt.generation:
			w.Header().Set("X-Goog-Generation", receipt.generation)
			write(receipt.result)
		default:
			t.Errorf("unexpected storage read: %s", r.URL)
			http.NotFound(w, r)
		}
	}
}
