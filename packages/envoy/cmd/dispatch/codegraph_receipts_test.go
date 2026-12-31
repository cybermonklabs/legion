package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"cloud.google.com/go/storage"
	"github.com/sjawhar/envoy/internal/codegraphbases"
	"github.com/sjawhar/envoy/internal/dispatch/codegraphsched"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"google.golang.org/api/option"
)

const (
	receiptRepo      = "github.com/example/private-repo"
	receiptRepoID    = 2617
	receiptEngine    = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	receiptCommit    = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	receiptJob       = "cgb-update-terminal-2"
	receiptRun       = "aa8969aa-624e-40a8-af9a-06d76a6d2cef"
	receiptPodWest   = "a87ad4bc-ce90-4c51-8bb7-eeca9a3b29f0"
	receiptPodCenter = "72982b77-3588-4c17-afa1-4bf88a9af401"
	receiptGenWest   = "33333333-3333-4333-8333-333333333333"
	receiptGenCenter = "44444444-4444-4444-8444-444444444444"
	receiptWest      = "proof-test-west"
	receiptCenter    = "proof-test-central"
	receiptPrefix    = "runs/v1/github.com/example/private-repo/repositories/2617/" + receiptEngine + "/" + receiptJob + "/"
	receiptIndexRoot = "v1/github.com/example/private-repo/repositories/2617/engines/" + receiptEngine + "/"
)

func TestCodegraphTerminalReceiptJoin(t *testing.T) {
	for _, row := range []struct {
		name               string
		change             func(*receiptStorage)
		wantWest           string
		wantCentral        string
		wantCentralReceipt bool
	}{
		{"distinct pods across both regions", nil, "ok", "ok", true},
		{"payload pod differs from listed key", func(f *receiptStorage) {
			f.centralReceipt["podUID"] = receiptPodWest
		}, "ok", "unresolved", false},
		{"wrong repository ID in payload", func(f *receiptStorage) {
			f.centralReceipt["repositoryId"] = 9027
		}, "ok", "unresolved", false},
		{"wrong attempt in payload", func(f *receiptStorage) {
			f.centralReceipt["attempt"] = 1
		}, "ok", "unresolved", false},
		{"base update receipt omits its generation", func(f *receiptStorage) {
			delete(f.centralReceipt, "generation")
		}, "ok", "unresolved", false},
		{"published generation differs from pod generation", func(f *receiptStorage) {
			f.centralReceipt["generation"] = receiptGenWest
		}, "ok", "unresolved", true},
		{"exact object version is missing", func(f *receiptStorage) {
			f.missingCentralVersion = true
		}, "ok", "unresolved", true},
		{"wrong pinned target", func(f *receiptStorage) {
			f.centralCommit = strings.Repeat("c", 40)
		}, "ok", "unresolved", true},
		{"central listing refused", func(f *receiptStorage) {
			f.refuseCentral = true
		}, "ok", "unresolved", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newReceiptStorage(t)
			if row.change != nil {
				row.change(f)
			}
			result, err := f.backend.RunResult(t.Context(), receiptRequest())
			if err != nil || result == nil {
				t.Fatalf("terminal observation = %+v, %v", result, err)
			}
			if west, central := result.Buckets["us-west1"], result.Buckets["us-central1"]; west.Result != row.wantWest || central.Result != row.wantCentral {
				t.Fatalf("regional results = %+v, want west=%s central=%s", result.Buckets, row.wantWest, row.wantCentral)
			}
			wantReceipts := map[string]int64{"gs://" + receiptWest + "/" + receiptPrefix + receiptPodWest + ".json": 17}
			if row.wantCentralReceipt {
				wantReceipts["gs://"+receiptCenter+"/"+receiptPrefix+receiptPodCenter+".json"] = 23
			}
			if !reflect.DeepEqual(result.Receipts, wantReceipts) || result.Outcome != "" {
				t.Fatalf("receipts = %v, outcome = %q, want %v and regional outcomes", result.Receipts, result.Outcome, wantReceipts)
			}
		})
	}
}

func TestCodegraphTerminalReceiptChecksMediaGenerationAtSchedulerStartup(t *testing.T) {
	for _, responseGeneration := range []string{"17", "18"} {
		t.Run(responseGeneration, func(t *testing.T) {
			object := receiptPrefix + receiptPodWest + ".json"
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				xmlPath := "/" + receiptWest + "/" + object
				jsonPath := "/storage/v1/b/" + receiptWest + "/o/" + object
				if r.Method != http.MethodGet || r.URL.Query().Get("generation") != "17" ||
					(r.URL.Path != xmlPath && (r.URL.Path != jsonPath || r.URL.Query().Get("alt") != "media")) {
					t.Errorf("expected the terminal receipt media at generation 17, got %s %s", r.Method, r.URL)
					http.NotFound(w, r)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("X-Goog-Generation", responseGeneration)
				err := json.NewEncoder(w).Encode(map[string]any{
					"job": receiptJob, "attempt": 2, "repositoryId": receiptRepoID,
					"podUID": receiptPodWest, "generation": receiptGenWest,
					"cluster": "proof-worker", "kubernetesServiceAccount": "proof-builds/proof-builder",
					"googleAccount": "proof@example.iam.gserviceaccount.com",
					"buckets":       map[string]any{"us-west1": map[string]string{"result": "ok", "entry": receiptGenWest}},
				})
				if err != nil {
					t.Error(err)
				}
			}))
			t.Cleanup(server.Close)
			t.Setenv("STORAGE_EMULATOR_HOST", server.URL)
			kubeconfig := filepath.Join(t.TempDir(), "kubeconfig")
			if err := os.WriteFile(kubeconfig, fmt.Appendf(nil, `apiVersion: v1
kind: Config
clusters:
- name: fixture
  cluster:
    server: %s
contexts:
- name: fixture
  context:
    cluster: fixture
    user: fixture
current-context: fixture
users:
- name: fixture
  user: {}
`, server.URL), 0600); err != nil {
				t.Fatal(err)
			}
			backend, err := openCodegraphBackend(t.Context(), codegraphConfig{kubeconfig: kubeconfig, namespace: "proof-builds"}, nil, "", nil)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = backend.store.Client.Close() })
			payload, err := backend.readTerminalPayload(t.Context(), receiptWest, receiptRequest(), receiptPodWest, 17)
			if responseGeneration == "17" {
				if err != nil || payload.PodUID != receiptPodWest {
					t.Fatalf("matching media generation returned Pod %q, %v", payload.PodUID, err)
				}
				return
			}
			if !errors.Is(err, codegraphbases.ErrObjectIntegrity) || payload.PodUID != "" {
				t.Fatalf("mismatched media generation returned Pod %q, %v; want object generation refusal", payload.PodUID, err)
			}
		})
	}
}

func TestCodegraphTerminalReceiptSupersession(t *testing.T) {
	for _, row := range []struct {
		name               string
		sequence           int64
		missing, withdrawn bool
		want               string
	}{
		{"usable newer sequence", 8, false, false, "superseded"},
		{"equal sequence", 7, false, false, "unresolved"},
		{"withdrawn newer sequence", 8, false, true, "unresolved"},
		{"missing newer sequence", 8, true, false, "unresolved"},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newReceiptStorage(t)
			f.centralReceipt["buckets"] = map[string]any{"us-central1": map[string]string{"result": "superseded"}}
			f.centralSequence, f.centralCommit = row.sequence, strings.Repeat("c", 40)
			f.missingCentralVersion, f.withdrawnCentral = row.missing, row.withdrawn
			result, err := f.backend.RunResult(t.Context(), receiptRequest())
			if err != nil || result == nil || result.Buckets["us-central1"].Result != row.want || result.Buckets["us-west1"].Result != "ok" {
				t.Fatalf("superseded receipt = %+v, %v, want central %s and west ok", result, err, row.want)
			}
		})
	}
}

func TestCodegraphTerminalReceiptUsesWholeJobFailureWhenNoPublicationResolved(t *testing.T) {
	f := newReceiptStorage(t)
	for _, row := range []struct {
		body    map[string]any
		outcome string
	}{
		{f.westReceipt, "invariant"},
		{f.centralReceipt, "preempted"},
	} {
		row.body["outcome"] = row.outcome
		row.body["buckets"] = map[string]any{}
	}
	result, err := f.backend.RunResult(t.Context(), receiptRequest())
	if err != nil || result == nil || result.Outcome != "invariant" || len(result.Receipts) != 2 {
		t.Fatalf("terminal failure = %+v, %v, want invariant with both receipt names", result, err)
	}
}

func TestCodegraphTerminalReceiptRejectsLegacyNameOnly(t *testing.T) {
	f := newReceiptStorage(t)
	request := receiptRequest()
	request.Source.RepositoryID = 0
	result, err := f.backend.RunResult(t.Context(), request)
	if result != nil || err == nil {
		t.Fatalf("legacy name-only attempt = %+v, %v, want refusal", result, err)
	}
}

func TestCodegraphTerminalReceiptRequiresAnUnreservedRepositoryHost(t *testing.T) {
	f := newReceiptStorage(t)
	request := receiptRequest()
	result, err := f.backend.RunResult(t.Context(), request)
	if err != nil || result == nil || len(result.Receipts) != 2 {
		t.Fatalf("github.com receipt observation = %+v, %v; want both receipts", result, err)
	}

	for _, host := range []string{"list", "grant-probe"} {
		t.Run(host, func(t *testing.T) {
			request.Source.Repo = host + "/example/private-repo"
			prefix, _, err := codegraphReceiptLocation(request)
			if err == nil || prefix != "" {
				t.Fatalf("reserved host %q produced receipt prefix %q with error %v", host, prefix, err)
			}
			result, err := f.backend.RunResult(t.Context(), request)
			if err == nil || result != nil || !strings.Contains(err.Error(), "reserved") {
				t.Fatalf("receipt from reserved host %q = %+v, %v; want reserved host refusal", host, result, err)
			}
		})
	}
}

func TestCodegraphListReceiptChecksRegionalSourceLists(t *testing.T) {
	for _, row := range []struct {
		name     string
		westList string
		wantWest string
	}{
		{"published empty list", `{"revision":12,"sources":[]}`, "ok"},
		{"valid newer list", `{"revision":13,"sources":[{"repo":"github.com/example/new-source","repositoryId":513,"defaultBranch":"main"}]}`, "superseded"},
		{"equal revision different contents", `{"revision":12,"sources":[{"repo":"github.com/example/new-source","repositoryId":513,"defaultBranch":"main"}]}`, "unresolved"},
		{"newer name-only list", `{"revision":13,"sources":[{"repo":"github.com/example/new-source","defaultBranch":"main"}]}`, "unresolved"},
		{"newer list missing contents", `{"revision":13}`, "unresolved"},
		{"unreadable source list", "", "unresolved"},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newReceiptStorage(t)
			request := f.listRequest()
			f.westList, f.centralList = row.westList, `{"revision":12,"sources":[]}`
			result, err := f.backend.RunResult(t.Context(), request)
			if err != nil || result == nil || result.Buckets["us-west1"].Result != row.wantWest ||
				result.Buckets["us-central1"].Result != "ok" || len(result.Receipts) != 1 {
				t.Fatalf("source list receipt = %+v, %v, want west %s and central ok", result, err, row.wantWest)
			}
		})
	}
}

func TestCodegraphListReceiptIgnoresPhaseSiblings(t *testing.T) {
	f := newReceiptStorage(t)
	request := f.listRequest()
	f.westList, f.centralList = `{"revision":12,"sources":[]}`, `{"revision":12,"sources":[]}`

	result, err := f.backend.RunResult(t.Context(), request)
	if err != nil || result == nil {
		t.Fatalf("list observation = %+v, %v; want the terminal receipt from page two", result, err)
	}
	want := map[string]int64{"gs://" + receiptWest + "/" + f.prefix + receiptPodWest + ".json": 17}
	if !reflect.DeepEqual(result.Receipts, want) ||
		result.Buckets["us-west1"].Result != "ok" || result.Buckets["us-central1"].Result != "ok" {
		t.Fatalf("list observation = %+v; want both publications proved by %v", result, want)
	}
}

func TestCodegraphListReceiptRefusesBaseIdentity(t *testing.T) {
	for field, value := range map[string]any{
		"repo":         receiptRepo,
		"repositoryId": receiptRepoID,
		"engineHash":   receiptEngine,
		"generation":   receiptGenWest,
		"parent":       map[string]string{"generation": receiptGenCenter, "bucket": receiptCenter},
	} {
		t.Run(field, func(t *testing.T) {
			f := newReceiptStorage(t)
			request := f.listRequest()
			f.westList, f.centralList = `{"revision":12,"sources":[]}`, `{"revision":12,"sources":[]}`
			f.westReceipt[field] = value
			result, err := f.backend.RunResult(t.Context(), request)
			if err == nil || result != nil {
				t.Fatalf("list receipt carrying %s = %+v, %v; want refusal", field, result, err)
			}
		})
	}
}

func (f *receiptStorage) listRequest() codegraphsched.JobRequest {
	f.prefix = "runs/v1/list/" + receiptRun + "/" + receiptJob + "/"
	f.centralReceipt = nil
	delete(f.westReceipt, "repositoryId")
	delete(f.westReceipt, "generation")
	f.westReceipt["run"], f.westReceipt["listRevision"] = receiptRun, 12
	f.westReceipt["phases"], f.westReceipt["bytes"], f.westReceipt["reason"] = []any{}, int64(0), ""
	f.westReceipt["buckets"] = map[string]any{
		"us-west1": map[string]string{"result": "ok"}, "us-central1": map[string]string{"result": "ok"},
	}
	request := receiptRequest()
	request.Kind, request.Source, request.Engine = codegraphsched.KindList, codegraphsched.Source{}, codegraphsched.Engine{}
	request.List = codegraphsched.SourceList{Revision: 12}
	return request
}

func TestCodegraphRetireReceiptRequiresBothIndexesToHaveNoListedGenerations(t *testing.T) {
	f := newReceiptStorage(t)
	f.centralIndexEmpty = true
	request := receiptRequest()
	request.Kind = codegraphsched.KindRetire
	for region, body := range map[string]map[string]any{"us-west1": f.westReceipt, "us-central1": f.centralReceipt} {
		body["buckets"] = map[string]any{region: map[string]string{"result": "ok"}}
	}
	result, err := f.backend.RunResult(t.Context(), request)
	if err != nil || result == nil || result.Buckets["us-west1"].Result != "unresolved" || result.Buckets["us-central1"].Result != "ok" {
		t.Fatalf("retire receipt = %+v, %v, want west unresolved and central ok", result, err)
	}
}

func TestCodegraphInitializerReceiptRequiresStrictReadback(t *testing.T) {
	f := newReceiptStorage(t)
	request := receiptRequest()
	request.Kind, request.Target, request.RunSequence = codegraphsched.KindInitializeIndex, "", 0
	f.westReceipt["buckets"] = map[string]any{"us-west1": map[string]string{"result": "ok"}}
	f.centralReceipt["buckets"] = map[string]any{"us-central1": map[string]string{"result": "ok"}}
	f.centralIndexEmpty = true
	f.centralIndexEntriesField = "Entries"

	result, err := f.backend.RunResult(t.Context(), request)
	if err != nil || result == nil {
		t.Fatalf("initializer observation = %+v, %v", result, err)
	}
	central := result.Buckets["us-central1"]
	if result.Buckets["us-west1"].Result != "ok" || central.Result != "unresolved" ||
		!strings.Contains(strings.ToLower(central.Reason), "entries") {
		t.Fatalf("initializer receipt accepted malformed readback: %+v", result.Buckets)
	}

	f.centralIndexEntriesField = ""
	result, err = f.backend.RunResult(t.Context(), request)
	if err != nil || result == nil || result.Buckets["us-central1"].Result != "ok" ||
		result.Buckets["us-west1"].Result != "ok" {
		t.Fatalf("initializer receipt refused strict readback: %+v, %v", result, err)
	}
	drift := request
	drift.Source.Test = true
	drift.Engine.Settings = map[string]string{"CODEGRAPH_VALUE_REFS": "1"}
	chain := codegraphsched.Chain{Source: drift.Source, Engine: drift.Engine}
	states, err := f.backend.ReadState(t.Context(), chain)
	if err == nil || !errors.Is(err, codegraphbases.ErrObjectIntegrity) || states[0].Readable || states[1].Readable {
		t.Fatalf("index inventory accepted a different engine settings row: %+v, %v", states, err)
	}
}

func TestCodegraphInitializerWaitsForIndexLostBeforeSettlement(t *testing.T) {
	f := newReceiptStorage(t)
	f.westIndexEmpty, f.centralIndexEmpty, f.centralIndexMissing, f.noSeedReceipts = true, true, true, true
	ctx := t.Context()
	db := storetest.Open(t).Pool
	now := time.Unix(1000000, 0).UTC()
	clock := func() time.Time { return now }
	admin := codegraphsched.NewAdmin(db, clock)
	request := receiptRequest()
	request.Source.Test, request.Source.DefaultBranch, request.Engine.Test = true, "main", true
	request.Engine.JSON, request.Engine.ArchiveSHA256 = json.RawMessage(`{}`), receiptEngine
	if err := admin.AddEngine(ctx, request.Engine); err != nil {
		t.Fatal(err)
	}
	if err := admin.AddSource(ctx, request.Source); err != nil {
		t.Fatal(err)
	}
	f.backend.metrics = &codegraphMetrics{}
	ports := &initializerReceiptPorts{codegraphBackend: &f.backend, jobs: make(map[string]codegraphsched.Job)}
	scheduler := codegraphsched.NewTestOnly(db, ports, clock)
	if err := scheduler.Tick(ctx); err != nil || len(ports.initializers) != 1 {
		t.Fatalf("initial tick got %d initializer Jobs and error %v", len(ports.initializers), err)
	}

	initializer := ports.initializers[0]
	prefix, _, err := codegraphReceiptLocation(initializer)
	if err != nil {
		t.Fatal(err)
	}
	f.prefix = prefix
	for region, receipt := range map[string]map[string]any{"us-west1": f.westReceipt, "us-central1": f.centralReceipt} {
		receipt["job"], receipt["attempt"] = initializer.Name, initializer.Attempt
		receipt["buckets"] = map[string]any{region: map[string]string{"result": "ok"}}
	}
	f.centralIndexMissing = false
	for _, bucket := range []string{receiptWest, receiptCenter} {
		if _, err := f.backend.store.ReadIndexForEngine(ctx, bucket, receiptRepo, receiptRepoID, storedCodegraphEngine(initializer.Engine)); err != nil {
			t.Fatalf("builder could not read the index before emitting success in %s: %v", bucket, err)
		}
	}
	job := ports.jobs[initializer.Name]
	job.Finished = true
	ports.jobs[initializer.Name] = job
	f.centralIndexMissing = true
	_ = scheduler.Tick(ctx)
	now = now.Add(2 * time.Minute)
	scheduler = codegraphsched.NewTestOnly(db, ports, clock)
	retryErr := scheduler.Tick(ctx)
	var sequence int64
	var outcome string
	if err := db.QueryRow(ctx, `select c.last_run_sequence, a.outcome from codegraph_chains c
		join codegraph_runs r on r.test = c.test and r.chain_id = c.chain_id
		join codegraph_attempts a using (run_id) where a.job_name = $1`, initializer.Name).Scan(&sequence, &outcome); err != nil {
		t.Fatal(err)
	}
	if len(ports.initializers) != 1 || sequence != 0 {
		t.Fatalf("index disappeared before settlement and scheduled another initializer: initializerJobs=%d sequence=%d outcome=%q error=%v",
			len(ports.initializers), sequence, outcome, retryErr)
	}
	if retryErr == nil || !strings.Contains(retryErr.Error(), "UNKNOWN") || !strings.Contains(retryErr.Error(), "us-central1") {
		t.Fatalf("loss before settlement did not report Central as unknown: %v", retryErr)
	}

	f.centralIndexMissing = false
	if err := scheduler.Tick(ctx); err != nil {
		t.Fatalf("restored index did not settle the original receipt: %v", err)
	}
	if err := db.QueryRow(ctx, `select last_run_sequence from codegraph_chains where test`).Scan(&sequence); err != nil {
		t.Fatal(err)
	}
	if len(ports.initializers) != 1 || sequence != 1 {
		t.Fatalf("restoration did not release the first build: initializerJobs=%d sequence=%d", len(ports.initializers), sequence)
	}
}

type initializerReceiptPorts struct {
	*codegraphBackend
	jobs         map[string]codegraphsched.Job
	initializers []codegraphsched.JobRequest
}

func (*initializerReceiptPorts) Head(context.Context, codegraphsched.Source) (string, error) {
	return receiptCommit, nil
}

func (*initializerReceiptPorts) RenderJob(codegraphsched.JobRequest) (json.RawMessage, error) {
	return json.RawMessage(`{}`), nil
}

func (p *initializerReceiptPorts) ListJobs(context.Context) (map[string]struct{}, error) {
	jobs := make(map[string]struct{}, len(p.jobs))
	for name := range p.jobs {
		jobs[name] = struct{}{}
	}
	return jobs, nil
}

func (p *initializerReceiptPorts) AdoptJob(_ context.Context, request codegraphsched.JobRequest, _ func() error) (codegraphsched.Job, error) {
	if job, ok := p.jobs[request.Name]; ok {
		return job, nil
	}
	return codegraphsched.Job{}, codegraphsched.ErrJobMissing
}

func (p *initializerReceiptPorts) CreateJob(_ context.Context, request codegraphsched.JobRequest, ownsLease func() error) (codegraphsched.Job, error) {
	if err := ownsLease(); err != nil {
		return codegraphsched.Job{}, err
	}
	if request.Kind == codegraphsched.KindInitializeIndex {
		p.initializers = append(p.initializers, request)
	}
	job := codegraphsched.Job{UID: request.Name + "-uid"}
	p.jobs[request.Name] = job
	return job, nil
}

func TestCodegraphRetireReceiptRefusesMisCasedIndexEntries(t *testing.T) {
	f := newReceiptStorage(t)
	f.centralIndexEmpty = true
	f.centralIndexEntriesField = "Entries"
	request := receiptRequest()
	request.Kind = codegraphsched.KindRetire
	f.centralReceipt["buckets"] = map[string]any{"us-central1": map[string]string{"result": "ok"}}

	result, err := f.backend.RunResult(t.Context(), request)
	if err != nil || result == nil {
		t.Fatalf("retirement observation = %+v, %v", result, err)
	}
	central := result.Buckets["us-central1"]
	if central.Result != "unresolved" || !strings.Contains(strings.ToLower(central.Reason), "entries") {
		t.Fatalf("retirement with a mis-cased index = %+v; want unreadable entries", central)
	}
}

func TestCodegraphMissingIndexDoesNotProveRetirementOrFreshness(t *testing.T) {
	f := newReceiptStorage(t)
	request := receiptRequest()
	request.Source.Test = true
	request.Kind = codegraphsched.KindRetire
	f.westReceipt["buckets"] = map[string]any{"us-west1": map[string]string{"result": "ok"}}
	f.centralReceipt["buckets"] = map[string]any{"us-central1": map[string]string{"result": "ok"}}
	f.centralIndexEmpty = true
	f.backend.metrics = &codegraphMetrics{lag: make(map[codegraphMetricKey]codegraphLagSample)}
	chain := codegraphsched.Chain{Source: request.Source, Engine: request.Engine}
	freshness := func() error {
		states, err := f.backend.ReadState(t.Context(), chain)
		if err != nil {
			t.Fatal(err)
		}
		return f.backend.ObserveLag(t.Context(), chain, receiptCommit, states)
	}
	if err := freshness(); err != nil || len(f.backend.metrics.lagSamples(true)) != 2 {
		t.Fatalf("complete inventory did not produce two known eligibility samples: %v", err)
	}
	f.centralIndexMissing = true
	if err := freshness(); err == nil || !strings.Contains(err.Error(), "us-central1: UNKNOWN") ||
		len(f.backend.metrics.lagSamples(true)) != 1 {
		t.Fatalf("missing Central index was counted in the eligibility population: %v", err)
	}
	result, err := f.backend.RunResult(t.Context(), request)
	if err != nil || result == nil || result.Buckets["us-central1"].Result != "unresolved" {
		t.Fatalf("missing index accepted as a completed retirement: %+v, %v", result, err)
	}
}

func TestCodegraphSequenceFloorIncludesRetiredEntriesAndRefusesMalformedIndex(t *testing.T) {
	f := newReceiptStorage(t)
	f.centralRetired = []codegraphbases.RetiredEntry{{
		Generation: "39f5d31e-c451-4505-9db8-94d3638ecd2e", RunSequence: 42, LeftAt: time.Unix(100, 0).UTC(),
	}}
	request := receiptRequest()
	chain := codegraphsched.Chain{Source: request.Source, Engine: request.Engine}
	states, err := f.backend.readBucketStates(t.Context(), chain, f.backend.config.test)
	if index := states[1]; err != nil || !index.Readable || index.HighestRunSequence != 42 || index.Newest == nil || index.Newest.RunSequence != 7 {
		t.Errorf("state did not retain the retired sequence floor: %+v, %v; want floor 42 and usable sequence 7", index, err)
	}
	f.centralIndexEntriesField = "Entries"
	states, err = f.backend.readBucketStates(t.Context(), chain, f.backend.config.test)
	if index := states[1]; err == nil || index.Readable || index.HighestRunSequence != 0 || index.Newest != nil {
		t.Fatalf("malformed index yielded a sequence floor or predecessor: %+v, %v", index, err)
	}
}

func TestCodegraphSeedReceiptInventoryRequiresBothRegions(t *testing.T) {
	f := newReceiptStorage(t)
	request := receiptRequest()
	request.Source.Test = request.Test
	chain := codegraphsched.Chain{Source: request.Source, Engine: request.Engine}
	f.refuseCentralSeedPage = true
	receipts, err := f.backend.ReadSeedReceipts(t.Context(), chain)
	if err == nil || !strings.Contains(err.Error(), "seed receipt page refused") || receipts[0] != nil || receipts[1] != nil {
		t.Fatalf("failed second page yielded a partial seed inventory: %+v, %v", receipts, err)
	}

	f.refuseCentralSeedPage = false
	receipts, err = f.backend.ReadSeedReceipts(t.Context(), chain)
	want := codegraphsched.SeedReceipts{
		{"gs://" + receiptWest + "/" + receiptIndexRoot + "seed-receipts/" + receiptGenWest + ".json": receiptGenWest},
		{"gs://" + receiptCenter + "/" + receiptIndexRoot + "seed-receipts/" + receiptGenCenter + ".json": receiptGenCenter},
	}
	if err != nil || !reflect.DeepEqual(receipts, want) {
		t.Fatalf("seed receipt inventory = %+v, %v; want both exact receipts %+v", receipts, err, want)
	}
}

func TestCodegraphTestBucketMarkerPrecedesInventoryReads(t *testing.T) {
	for _, surface := range []string{"indexes", "seed_receipts", "terminal_receipts"} {
		t.Run(surface, func(t *testing.T) {
			f := newReceiptStorage(t)
			request := receiptRequest()
			request.Source.Test = true
			chain := codegraphsched.Chain{Source: request.Source, Engine: request.Engine}
			read := func() (bool, error) {
				switch surface {
				case "indexes":
					states, err := f.backend.ReadState(t.Context(), chain)
					return states[0].Readable && states[1].Readable, err
				case "seed_receipts":
					receipts, err := f.backend.ReadSeedReceipts(t.Context(), chain)
					return len(receipts[0]) == 1 && len(receipts[1]) == 1, err
				default:
					result, err := f.backend.RunResult(t.Context(), request)
					return result != nil && len(result.Buckets) == 2, err
				}
			}

			f.centralProductionMarker.Store(true)
			complete, err := read()
			if complete || err == nil || !strings.Contains(err.Error(), `has role "production"`) ||
				f.observationReads.Load() != 0 {
				t.Fatalf("wrong marker allowed %s inventory: complete=%t requests=%d error=%v", surface, complete, f.observationReads.Load(), err)
			}

			f.centralProductionMarker.Store(false)
			complete, err = read()
			if !complete || err != nil || f.observationReads.Load() == 0 {
				t.Fatalf("test markers did not admit %s inventory: complete=%t requests=%d error=%v", surface, complete, f.observationReads.Load(), err)
			}
		})
	}
}

func TestCodegraphHeadRequiresTheEnrolledRepositoryIdentity(t *testing.T) {
	for _, row := range []struct {
		name, fullName string
		repositoryID   int64
		branchReadable bool
	}{
		{"enrolled repository", "example/private-repo", receiptRepoID, true},
		{"same-name replacement", "example/private-repo", 9238, false},
		{"redirected repository", "example/renamed-repo", receiptRepoID, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/repos/example/private-repo":
					fmt.Fprintf(w, `{"id":%d,"full_name":%q,"default_branch":"main"}`, row.repositoryID, row.fullName)
				case "/repos/example/private-repo/git/ref/heads/main":
					if !row.branchReadable {
						t.Error("branch was read after the repository identity changed")
					}
					fmt.Fprintf(w, `{"ref":"refs/heads/main","object":{"sha":%q}}`, receiptCommit)
				default:
					t.Errorf("unexpected GitHub request %s", r.URL)
					http.NotFound(w, r)
				}
			}))
			t.Cleanup(server.Close)
			f := newReceiptStorage(t)
			reader, err := githubapp.NewRepositoryReader(server.URL, func(context.Context, string, string) (string, int64, time.Time, error) {
				return "fixture-token", 1, time.Now().Add(time.Hour), nil
			})
			if err != nil {
				t.Fatal(err)
			}
			f.backend.github = reader
			source := codegraphsched.Source{Repo: receiptRepo, RepositoryID: receiptRepoID, DefaultBranch: "main", Test: true}
			head, err := f.backend.Head(t.Context(), source)
			if row.branchReadable && (err != nil || head != receiptCommit) || !row.branchReadable && (err == nil || head != "") {
				t.Fatalf("head = %q, %v, want branch readable=%t", head, err, row.branchReadable)
			}
		})
	}
}

func receiptRequest() codegraphsched.JobRequest {
	return codegraphsched.JobRequest{
		Kind: codegraphsched.KindUpdate, Name: receiptJob, RunID: receiptRun, Attempt: 2, RunSequence: 7, Test: true,
		Source: codegraphsched.Source{Repo: receiptRepo, RepositoryID: receiptRepoID},
		Engine: codegraphsched.Engine{Hash: receiptEngine, Release: "v1.2.3", Settings: map[string]string{}}, Target: receiptCommit,
	}
}

type receiptStorage struct {
	backend                                                codegraphBackend
	prefix, westList, centralList                          string
	westReceipt, centralReceipt                            map[string]any
	centralCommit                                          string
	centralSequence                                        int64
	refuseCentral, missingCentralVersion, withdrawnCentral bool
	westIndexEmpty, centralIndexEmpty                      bool
	westIndexMissing, centralIndexMissing                  bool
	centralIndexEntriesField                               string
	centralRetired                                         []codegraphbases.RetiredEntry
	noSeedReceipts                                         bool
	westWithdrawn                                          []string
	westIndexBody                                          []byte
	refuseCentralSeedPage                                  bool
	centralProductionMarker                                atomic.Bool
	observationReads                                       atomic.Int32
}

func newReceiptStorage(t *testing.T) *receiptStorage {
	t.Helper()
	body := func(pod, region, generation string) map[string]any {
		return map[string]any{
			"job": receiptJob, "attempt": 2, "repositoryId": receiptRepoID, "podUID": pod, "generation": generation,
			"cluster": "proof-worker", "kubernetesServiceAccount": "proof-builds/proof-builder", "googleAccount": "proof@example.iam.gserviceaccount.com",
			"buckets": map[string]any{region: map[string]string{"result": "ok", "entry": generation}},
		}
	}
	f := &receiptStorage{prefix: receiptPrefix, centralCommit: receiptCommit, centralSequence: 7,
		westReceipt: body(receiptPodWest, "us-west1", receiptGenWest), centralReceipt: body(receiptPodCenter, "us-central1", receiptGenCenter),
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		bucket, path, ok := strings.Cut(strings.TrimPrefix(r.URL.Path, "/storage/v1/b/"), "/o")
		if !ok || r.Method != http.MethodGet || (bucket != receiptWest && bucket != receiptCenter) {
			t.Errorf("unexpected storage request %s %s", r.Method, r.URL)
			http.NotFound(w, r)
			return
		}
		central := bucket == receiptCenter
		pod, generation, number, result, commit, sequence := receiptPodWest, receiptGenWest, 17, f.westReceipt, receiptCommit, int64(7)
		if central {
			pod, generation, number, result, commit, sequence = receiptPodCenter, receiptGenCenter, 23, f.centralReceipt, f.centralCommit, f.centralSequence
		}
		write := func(value any) {
			if err := json.NewEncoder(w).Encode(value); err != nil {
				t.Error(err)
			}
		}
		if path == "/v1/bucket-role.json" && r.URL.Query().Get("alt") == "media" {
			role := "test"
			if central && f.centralProductionMarker.Load() {
				role = "production"
			}
			write(map[string]string{"role": role})
			return
		}
		f.observationReads.Add(1)
		seedPrefix := receiptIndexRoot + "seed-receipts/"
		seedObject := seedPrefix + generation + ".json"
		if path == "" && r.URL.Query().Get("prefix") == seedPrefix {
			if f.noSeedReceipts {
				write(map[string]any{"items": []any{}})
				return
			}
			if central && r.URL.Query().Get("pageToken") == "" {
				write(map[string]any{"nextPageToken": "seed-page"})
				return
			}
			if central && f.refuseCentralSeedPage {
				w.WriteHeader(http.StatusForbidden)
				write(map[string]any{"error": map[string]string{"message": "seed receipt page refused"}})
				return
			}
			write(map[string]any{"items": []map[string]string{{"name": seedObject, "generation": fmt.Sprint(number)}}})
			return
		}
		if path == "/"+seedObject && r.URL.Query().Get("alt") == "media" {
			if r.URL.Query().Get("generation") != fmt.Sprint(number) {
				t.Errorf("seed receipt was read without its listed object generation: %s", r.URL)
				http.NotFound(w, r)
				return
			}
			w.Header().Set("X-Goog-Generation", fmt.Sprint(number))
			write(map[string]any{"repo": receiptRepo, "repositoryId": receiptRepoID, "engine": receiptEngine, "generation": generation})
			return
		}
		object := f.prefix + pod + ".json"
		if path == "" {
			if r.URL.Query().Get("prefix") != f.prefix {
				t.Errorf("unexpected receipt prefix in %s", r.URL)
				http.NotFound(w, r)
				return
			}
			if central && f.refuseCentral {
				w.WriteHeader(http.StatusForbidden)
				write(map[string]any{"error": map[string]string{"message": "receipt listing refused"}})
				return
			}
			if !central && r.URL.Query().Get("pageToken") == "" {
				write(map[string]any{"nextPageToken": "terminal-page", "items": []map[string]string{
					{"name": f.prefix + pod + ".phase-1.json", "generation": "13"},
					{"name": f.prefix + pod + ".parse-trace.zst", "generation": "14"},
					{"name": f.prefix + "nested/" + pod + ".json", "generation": "15"},
				}})
				return
			}
			if result == nil {
				write(map[string]any{"items": []any{}})
				return
			}
			write(map[string]any{"items": []map[string]string{{"name": object, "generation": fmt.Sprint(number)}}})
			return
		}
		if path == "/"+object && r.URL.Query().Get("alt") == "media" {
			if r.URL.Query().Get("generation") != fmt.Sprint(number) {
				t.Errorf("terminal receipt was read without its listed object generation: %s", r.URL)
				http.NotFound(w, r)
				return
			}
			w.Header().Set("X-Goog-Generation", fmt.Sprint(number))
			write(result)
			return
		}
		if path == "/v1/sources.json" && r.URL.Query().Get("alt") == "media" {
			body := f.westList
			if central {
				body = f.centralList
			}
			if body == "" {
				w.WriteHeader(http.StatusForbidden)
				write(map[string]any{"error": map[string]string{"message": "source list unreadable"}})
				return
			}
			w.Header().Set("X-Goog-Generation", "41")
			_, _ = fmt.Fprint(w, body)
			return
		}
		manifest := receiptIndexRoot + "generations/" + generation + "/manifest.json"
		database := receiptIndexRoot + "generations/" + generation + "/codegraph.db.zst"
		if path == "/"+receiptIndexRoot+"index.json" && r.URL.Query().Get("alt") == "media" {
			if central && f.centralIndexMissing || !central && f.westIndexMissing {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("X-Goog-Generation", "31")
			if !central && f.westIndexBody != nil {
				_, _ = w.Write(f.westIndexBody)
				return
			}
			ref := func(name string, version int) map[string]any {
				return map[string]any{"object": name, "objectGeneration": version, "size": 51, "sha256": receiptEngine}
			}
			entries := []map[string]any{{
				"repositoryId": receiptRepoID, "generation": generation, "commit": commit, "tree": receiptCommit,
				"parent": "39f5d31e-c451-4505-9db8-94d3638ecd2e", "created": "2026-01-10T00:00:00Z",
				"publishedAt": "2026-01-10T00:00:00Z",
				"run":         receiptRun, "runSequence": sequence, "kind": "update", "manifest": ref(manifest, 33), "database": ref(database, 34),
				"raw": map[string]any{"size": 51, "sha256": receiptEngine}, "withdrawn": central && f.withdrawnCentral,
			}}
			if (central && f.centralIndexEmpty) || (!central && f.westIndexEmpty) {
				entries = []map[string]any{}
			}
			entriesField := "entries"
			if central && f.centralIndexEntriesField != "" {
				entriesField = f.centralIndexEntriesField
			}
			retired := []codegraphbases.RetiredEntry{}
			if central && f.centralRetired != nil {
				retired = f.centralRetired
			}
			withdrawn := []string{}
			if !central && f.westWithdrawn != nil {
				withdrawn = f.westWithdrawn
			}
			write(map[string]any{
				"engine":     map[string]any{"hash": receiptEngine, "release": "v1.2.3", "settings": map[string]string{}},
				entriesField: entries, "withdrawn": withdrawn, "retired": retired,
			})
			return
		}
		if path == "/"+manifest || path == "/"+database {
			wanted := "33"
			if path == "/"+database {
				wanted = "34"
			}
			if r.URL.Query().Get("generation") != wanted {
				t.Errorf("object was read without its exact generation: %s", r.URL)
				http.NotFound(w, r)
				return
			}
			if path == "/"+database && central && f.missingCentralVersion {
				w.WriteHeader(http.StatusNotFound)
				write(map[string]any{"error": map[string]string{"message": "named database generation missing"}})
				return
			}
			write(map[string]string{"bucket": bucket, "name": strings.TrimPrefix(path, "/"), "generation": wanted, "size": "51"})
			return
		}
		t.Errorf("unexpected storage object read %s", r.URL)
		http.NotFound(w, r)
	}))
	t.Cleanup(server.Close)
	client, err := storage.NewClient(t.Context(), option.WithEndpoint(server.URL+"/storage/v1/"), option.WithoutAuthentication(), storage.WithJSONReads())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	f.backend = codegraphBackend{store: codegraphbases.Store{Client: client}, config: codegraphConfig{
		namespace: "proof-builds", serviceAccount: "proof-builder", googleAccount: "proof@example.iam.gserviceaccount.com",
		test: codegraphbases.BucketPair{"us-west1": receiptWest, "us-central1": receiptCenter},
	}}
	return f
}
