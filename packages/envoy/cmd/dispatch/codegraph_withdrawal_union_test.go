package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"cloud.google.com/go/storage"
	"github.com/sjawhar/envoy/internal/codegraphbases"
	"github.com/sjawhar/envoy/internal/dispatch/codegraphsched"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"google.golang.org/api/option"
)

// The chain these tests observe. West lists an older generation at unionOldCommit and
// receiptGenWest at the head; Central lists receiptGenCenter at the head with a lower
// sequence than West's newest, so West's newest is the predecessor unless it is withdrawn.
const (
	unionOldGeneration   = "55555555-5555-4555-8555-555555555555"
	unionOtherGeneration = "66666666-6666-4666-8666-666666666666"
	unionOldCommit       = "cccccccccccccccccccccccccccccccccccccccc"
	unionOldSequence     = 5
	unionCentralSequence = 6
	unionWestSequence    = 7
	unionPushAge         = 10 * time.Minute
)

type unionPorts struct {
	*initializerReceiptPorts
	mu           sync.Mutex
	results      map[string]*codegraphsched.Result
	observations int
}

func (p *unionPorts) ReadState(ctx context.Context, chain codegraphsched.Chain) ([2]codegraphsched.BucketState, error) {
	p.mu.Lock()
	p.observations++
	p.mu.Unlock()
	return p.initializerReceiptPorts.ReadState(ctx, chain)
}

func (p *unionPorts) RunResult(_ context.Context, request codegraphsched.JobRequest) (*codegraphsched.Result, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	result, ok := p.results[request.Name]
	if !ok {
		return nil, fmt.Errorf("fixture has no result for Job %s", request.Name)
	}
	return result, nil
}

type unionRig struct {
	t          *testing.T
	db         codegraphsched.DB
	backend    *codegraphBackend
	ports      *unionPorts
	scheduler  *codegraphsched.Scheduler
	admin      *codegraphsched.Admin
	chain      string
	indexName  string
	mu         sync.Mutex
	indexes    map[string][]byte
	denied     map[string]bool // buckets whose index read the fake storage refuses before any byte
	indexReads map[string]int
}

func unionEntry(generation, commit string, sequence int64, withdrawn bool) map[string]any {
	prefix := receiptIndexRoot + "generations/" + generation + "/"
	ref := func(name string, version int) map[string]any {
		return map[string]any{"object": prefix + name, "objectGeneration": version, "size": 51, "sha256": receiptEngine}
	}
	return map[string]any{
		"repositoryId": receiptRepoID, "generation": generation, "commit": commit, "tree": commit,
		"parent": "39f5d31e-c451-4505-9db8-94d3638ecd2e", "created": "2026-01-10T00:00:00Z", "publishedAt": "2026-01-10T00:00:00Z",
		"run": receiptRun, "runSequence": sequence, "kind": "update",
		"manifest": ref("manifest.json", 33), "database": ref("codegraph.db.zst", 34),
		"raw": map[string]any{"size": 51, "sha256": receiptEngine}, "withdrawn": withdrawn,
	}
}

// unionIndexBody writes the index with its withdrawal list first, so a body cut inside
// the entries still holds a withdrawal list that parses.
func unionIndexBody(t *testing.T, withdrawn []string, entries ...any) []byte {
	t.Helper()
	if withdrawn == nil {
		withdrawn = []string{}
	}
	if entries == nil {
		entries = []any{}
	}
	list, err := json.Marshal(withdrawn)
	if err != nil {
		t.Fatal(err)
	}
	listed, err := json.Marshal(entries)
	if err != nil {
		t.Fatal(err)
	}
	return []byte(`{"withdrawn":` + string(list) + `,"engine":{"hash":"` + receiptEngine + `","release":"v1.2.3","settings":{}},"retired":[],"entries":` + string(listed) + `}`)
}

func westIndexBody(t *testing.T) []byte {
	return unionIndexBody(t, nil,
		unionEntry(unionOldGeneration, unionOldCommit, unionOldSequence, false),
		unionEntry(receiptGenWest, receiptCommit, unionWestSequence, false))
}

// centralIndexBody lists receiptGenCenter at the head and the given index-level withdrawals.
func centralIndexBody(t *testing.T, withdrawn ...string) []byte {
	return unionIndexBody(t, withdrawn, unionEntry(receiptGenCenter, receiptCommit, unionCentralSequence, false))
}

// truncatedCentralIndexBody is Central's index cut inside its second entry: the read fails
// after the withdrawal list and the first entry parse.
func truncatedCentralIndexBody(t *testing.T, withdrawn ...string) []byte {
	whole := string(unionIndexBody(t, withdrawn,
		unionEntry(receiptGenCenter, receiptCommit, unionCentralSequence, false),
		unionEntry(unionOtherGeneration, receiptCommit, unionCentralSequence-1, false)))
	cut := strings.LastIndex(whole, `{"commit"`)
	if cut < 0 {
		t.Fatal("fixture index has no second entry to cut")
	}
	return []byte(whole[:cut+len(`{"commit":"cc`)])
}

// malformedCentralIndexBody is Central's whole index with one entry that does not parse.
func malformedCentralIndexBody(t *testing.T, withdrawn ...string) []byte {
	return unionIndexBody(t, withdrawn, unionEntry(receiptGenCenter, receiptCommit, unionCentralSequence, false), "not an index entry")
}

func newUnionRig(t *testing.T, west, central []byte) *unionRig {
	t.Helper()
	ctx := t.Context()
	db := storetest.Open(t).Pool
	now := time.Now().UTC()
	clock := func() time.Time { return now }
	indexName, err := codegraphbases.IndexObjectName(receiptRepo, receiptRepoID, receiptEngine)
	if err != nil {
		t.Fatal(err)
	}
	rig := &unionRig{t: t, db: db, indexName: indexName, indexes: map[string][]byte{receiptWest: west, receiptCenter: central}, denied: make(map[string]bool), indexReads: make(map[string]int)}

	objects := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		bucket, path, ok := strings.Cut(strings.TrimPrefix(r.URL.Path, "/storage/v1/b/"), "/o")
		if !ok || r.Method != http.MethodGet || (bucket != receiptWest && bucket != receiptCenter) {
			t.Errorf("unexpected storage request %s %s", r.Method, r.URL)
			http.NotFound(w, r)
			return
		}
		media := r.URL.Query().Get("alt") == "media"
		switch {
		case path == "/v1/bucket-role.json" && media:
			_, _ = fmt.Fprint(w, `{"role":"test"}`)
		case path == "/"+indexName && media:
			rig.mu.Lock()
			body, denied := rig.indexes[bucket], rig.denied[bucket]
			rig.indexReads[bucket]++
			rig.mu.Unlock()
			if denied {
				w.WriteHeader(http.StatusForbidden)
				_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"code": http.StatusForbidden, "message": "fixture refused the index"}})
				return
			}
			if body == nil {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("X-Goog-Generation", "31")
			_, _ = w.Write(body)
		case strings.HasPrefix(path, "/"+receiptIndexRoot+"generations/") && !media:
			name := strings.TrimPrefix(path, "/")
			wanted := "33"
			if strings.HasSuffix(name, "/codegraph.db.zst") {
				wanted = "34"
			}
			if r.URL.Query().Get("generation") != wanted {
				t.Errorf("object was read without its exact generation: %s", r.URL)
				http.NotFound(w, r)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"bucket": bucket, "name": name, "generation": wanted, "size": "51"})
		default:
			t.Errorf("unexpected storage object read %s", r.URL)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(objects.Close)
	client, err := storage.NewClient(ctx, option.WithEndpoint(objects.URL+"/storage/v1/"), option.WithoutAuthentication(), storage.WithJSONReads())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })

	// GitHub's branch activity: the branch was created at unionOldCommit two hours ago, and
	// the head was pushed unionPushAge ago. A base at the head has no lag; a base at
	// unionOldCommit lags by unionPushAge.
	gitHub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		const repository = "/repos/example/private-repo/"
		switch {
		case r.URL.Path == repository+"activity":
			asOf := time.Now().UTC()
			_ = json.NewEncoder(w).Encode([]map[string]string{
				{"ref": "refs/heads/main", "activity_type": "push", "before": unionOldCommit, "after": receiptCommit, "timestamp": asOf.Add(-unionPushAge).Format(time.RFC3339)},
				{"ref": "refs/heads/main", "activity_type": "branch_creation", "before": strings.Repeat("0", 40), "after": unionOldCommit, "timestamp": asOf.Add(-2 * time.Hour).Format(time.RFC3339)},
			})
		case r.URL.Path == repository+"compare/"+unionOldCommit+"..."+receiptCommit:
			_, _ = fmt.Fprint(w, `{"status":"ahead"}`)
		case r.URL.Path == repository+"compare/"+receiptCommit+"..."+unionOldCommit:
			_, _ = fmt.Fprint(w, `{"status":"behind"}`)
		default:
			t.Errorf("unexpected GitHub request %s", r.URL)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(gitHub.Close)
	reader, err := githubapp.NewRepositoryReader(gitHub.URL, func(context.Context, string, string) (string, int64, time.Time, error) {
		return "fixture-token", 1, time.Now().Add(time.Hour), nil
	})
	if err != nil {
		t.Fatal(err)
	}

	rig.backend = &codegraphBackend{
		store: codegraphbases.Store{Client: client}, github: reader, githubURL: gitHub.URL,
		metrics: &codegraphMetrics{failed: make(map[codegraphMetricKey]bool), lag: make(map[codegraphMetricKey]codegraphLagSample)},
		config: codegraphConfig{
			namespace: "proof-builds", serviceAccount: "proof-builder", googleAccount: "proof@example.iam.gserviceaccount.com",
			test: codegraphbases.BucketPair{"us-west1": receiptWest, "us-central1": receiptCenter},
		},
	}
	rig.ports = &unionPorts{
		initializerReceiptPorts: &initializerReceiptPorts{codegraphBackend: rig.backend, jobs: make(map[string]codegraphsched.Job)},
		results:                 make(map[string]*codegraphsched.Result),
	}
	rig.scheduler = codegraphsched.NewTestOnly(db, rig.ports, clock)
	rig.admin = codegraphsched.NewAdmin(db, clock)

	// The chain is past bootstrap: both regional indexes are verified through sequence 7, and
	// nothing is due until Repair finds the chain behind.
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`insert into codegraph_sources (test, repository_id, repo, default_branch) values (true, $1, $2, 'main')`, receiptRepoID, receiptRepo)
	exec(`insert into codegraph_engines (test, hash, release, archive_sha256, engine_json, settings, state, activated_at)
		values (true, $1, 'v1.2.3', $1, '{}', '{}', 'active', $2)`, receiptEngine, now)
	if err := db.QueryRow(ctx, `insert into codegraph_chains (test, repository_id, engine_hash, next_gc_at, due_version, covered_version, last_run_sequence, indexes_initialized_at)
		values (true, $1, $2, $3, 1, 1, $4, $5) returning chain_id::text`,
		receiptRepoID, receiptEngine, now.Add(24*time.Hour), unionWestSequence, now).Scan(&rig.chain); err != nil {
		t.Fatal(err)
	}
	for region, bucket := range rig.backend.config.test {
		exec(`insert into codegraph_index_watermarks (test, chain_id, repo, region, bucket, verified_sequence) values (true, $1, $2, $3, $4, $5)`,
			rig.chain, receiptRepo, region, bucket, unionWestSequence)
	}
	return rig
}

func (rig *unionRig) dueVersion() int64 {
	rig.t.Helper()
	var due int64
	if err := rig.db.QueryRow(rig.t.Context(), `select due_version from codegraph_chains where chain_id = $1`, rig.chain).Scan(&due); err != nil {
		rig.t.Fatal(err)
	}
	return due
}

// startedPredecessor makes the chain due if Repair did not, ticks once and returns the
// predecessor of the build the tick started.
func (rig *unionRig) startedPredecessor() (string, codegraphsched.JobKind) {
	rig.t.Helper()
	ctx := rig.t.Context()
	if _, err := rig.db.Exec(ctx, `update codegraph_chains set due_version = covered_version + 1 where chain_id = $1 and due_version = covered_version`, rig.chain); err != nil {
		rig.t.Fatal(err)
	}
	if err := rig.scheduler.Tick(ctx); err != nil {
		rig.t.Logf("tick: %v", err)
	}
	var request codegraphsched.JobRequest
	if err := rig.db.QueryRow(ctx, `select request from codegraph_runs where test and chain_id = $1 and kind in ('full', 'update')
		order by run_sequence desc limit 1`, rig.chain).Scan(&request); err != nil {
		rig.t.Fatalf("the due chain started no build: %v", err)
	}
	return request.Predecessor, request.Kind
}

func (rig *unionRig) partialReason(bucket string) string {
	return "index-partial: gs://" + bucket + "/" + rig.indexName
}

func (rig *unionRig) observedChain() codegraphsched.Chain {
	return codegraphsched.Chain{ID: rig.chain,
		Source: codegraphsched.Source{Repo: receiptRepo, RepositoryID: receiptRepoID, DefaultBranch: "main", Test: true},
		Engine: codegraphsched.Engine{Hash: receiptEngine, Release: "v1.2.3", Settings: map[string]string{}, State: codegraphsched.Active, Test: true},
	}
}

func (rig *unionRig) takeReads() (west, central, observations int) {
	rig.mu.Lock()
	west, central = rig.indexReads[receiptWest], rig.indexReads[receiptCenter]
	rig.indexReads = make(map[string]int)
	rig.mu.Unlock()
	rig.ports.mu.Lock()
	observations, rig.ports.observations = rig.ports.observations, 0
	rig.ports.mu.Unlock()
	return west, central, observations
}

// Ruling 196: Central's index withdraws the generation that West lists as its newest. The
// scheduler must not offer it as the update's predecessor or count West as current with it.
func TestCodegraphSchedulerHonoursCentralWithdrawalOfWestNewest(t *testing.T) {
	t.Parallel()
	rig := newUnionRig(t, westIndexBody(t), centralIndexBody(t, receiptGenWest))
	if err := rig.scheduler.Repair(t.Context()); err != nil {
		t.Logf("repair: %v", err)
	}
	if due := rig.dueVersion(); due != 2 {
		t.Errorf("Repair left due_version %d: West's newest generation %s counted as current although Central withdraws it; want the chain behind (due_version 2)", due, receiptGenWest)
	}
	predecessor, kind := rig.startedPredecessor()
	if predecessor == receiptGenWest || predecessor != receiptGenCenter || kind != codegraphsched.KindUpdate {
		t.Errorf("the build started as %s from predecessor %q; want an update from Central's %s, never from %s that Central withdraws", kind, predecessor, receiptGenCenter, receiptGenWest)
	}
}

// Rulings 196b and 196d: Central's index is read only partly, and the part that parsed
// withdraws West's newest generation.
func TestCodegraphSchedulerHonoursAPartlyReadCentralWithdrawal(t *testing.T) {
	t.Parallel()
	for _, arm := range []struct {
		name    string
		central func(*testing.T, ...string) []byte
	}{
		{"cut-body", truncatedCentralIndexBody},
		{"malformed-entry", malformedCentralIndexBody},
	} {
		t.Run(arm.name, func(t *testing.T) {
			t.Parallel()
			rig := newUnionRig(t, westIndexBody(t), arm.central(t, receiptGenWest))
			err := rig.scheduler.Repair(t.Context())
			reason := "us-central1: " + rig.partialReason(receiptCenter)
			switch {
			case err == nil:
				t.Errorf("Repair reported no error for Central's partly read index; want %q", reason)
			case !strings.Contains(err.Error(), reason):
				t.Errorf("Repair error %q does not carry the typed reason %q", err, reason)
			case strings.Contains(err.Error(), "decode") || strings.Contains(err.Error(), "jsontext") || strings.Contains(err.Error(), "entry"):
				t.Errorf("Repair error %q carries index text beyond the typed reason", err)
			}
			if due := rig.dueVersion(); due != 2 {
				t.Errorf("Repair left due_version %d: West's newest generation %s counted as current although Central's partly read index withdraws it", due, receiptGenWest)
			}
			predecessor, kind := rig.startedPredecessor()
			if predecessor == receiptGenWest || predecessor != unionOldGeneration || kind != codegraphsched.KindUpdate {
				t.Errorf("the build started as %s from predecessor %q; want an update from West's %s, never from %s that Central's parsed withdrawal names", kind, predecessor, unionOldGeneration, receiptGenWest)
			}
		})
	}
}

// Ruling 196c: the lag the scheduler reports for West counts Central's withdrawal, so it is
// measured from West's newest usable generation, not from the withdrawn one at the head.
func TestCodegraphSchedulerLagCountsACentralWithdrawal(t *testing.T) {
	t.Parallel()
	rig := newUnionRig(t, westIndexBody(t), centralIndexBody(t, receiptGenWest))
	if err := rig.scheduler.Repair(t.Context()); err != nil {
		t.Logf("repair: %v", err)
	}
	lag := func(bucket string) *float64 {
		rig.backend.metrics.mu.Lock()
		defer rig.backend.metrics.mu.Unlock()
		return rig.backend.metrics.lag[codegraphMetricKey{repo: receiptRepo, engine: receiptEngine, bucket: bucket, test: true}].seconds
	}
	if west := lag(receiptWest); west == nil || *west < (unionPushAge-time.Minute).Seconds() {
		t.Errorf("West lag = %v seconds; want about %v from %s at %s, because Central withdraws %s at the head", deref(west), unionPushAge.Seconds(), unionOldGeneration, unionOldCommit, receiptGenWest)
	}
	if central := lag(receiptCenter); central == nil || *central != 0 {
		t.Errorf("Central lag = %v seconds; want 0 from %s at the head", deref(central), receiptGenCenter)
	}
}

func deref(seconds *float64) any {
	if seconds == nil {
		return "none"
	}
	return *seconds
}

// Control for rulings 196 and 196b: a generation that no parsed entry withdraws stays
// selectable, with a complete read and with a partly read Central index.
func TestCodegraphSchedulerKeepsAnUnwithdrawnGenerationSelectable(t *testing.T) {
	t.Parallel()
	for _, arm := range []struct {
		name    string
		central func(*testing.T, ...string) []byte
	}{
		{"complete", centralIndexBody},
		{"cut-body", truncatedCentralIndexBody},
	} {
		t.Run(arm.name, func(t *testing.T) {
			t.Parallel()
			rig := newUnionRig(t, westIndexBody(t), arm.central(t, unionOtherGeneration))
			if err := rig.scheduler.Repair(t.Context()); err != nil {
				t.Logf("repair: %v", err)
			}
			if due := rig.dueVersion(); due != 1 {
				t.Errorf("Repair moved due_version to %d; West's newest %s at the head is withdrawn by no index", due, receiptGenWest)
			}
			if predecessor, kind := rig.startedPredecessor(); predecessor != receiptGenWest || kind != codegraphsched.KindUpdate {
				t.Errorf("the build started as %s from predecessor %q; want an update from West's %s, which no index withdraws", kind, predecessor, receiptGenWest)
			}
		})
	}
}

// Control for ruling 196c item 5: complete reads give no index-partial reason, also when
// Central's complete index withdraws West's newest generation.
func TestCodegraphSchedulerCompleteReadsGiveNoIndexPartialReason(t *testing.T) {
	t.Parallel()
	rig := newUnionRig(t, westIndexBody(t), centralIndexBody(t, receiptGenWest))
	if err := rig.scheduler.Repair(t.Context()); err != nil && (strings.Contains(err.Error(), "index-partial") || strings.Contains(err.Error(), "index-unreadable")) {
		t.Errorf("Repair error %q gives a partial-read reason for complete reads", err)
	}
	if _, err := rig.backend.ReadState(t.Context(), codegraphsched.Chain{ID: rig.chain,
		Source: codegraphsched.Source{Repo: receiptRepo, RepositoryID: receiptRepoID, DefaultBranch: "main", Test: true},
		Engine: codegraphsched.Engine{Hash: receiptEngine, Release: "v1.2.3", Settings: map[string]string{}, State: codegraphsched.Active, Test: true},
	}); err != nil {
		t.Errorf("ReadState of two complete indexes = %v, want no error", err)
	}
}

// Control for ruling 196d item 2: a complete read gives no index-unreadable text, both when
// every index is complete and beside a Central index that cannot be read at all.
func TestCodegraphSchedulerCompleteReadsGiveNoIndexUnreadableReason(t *testing.T) {
	t.Parallel()
	for _, arm := range []struct {
		name        string
		denyCentral bool
	}{
		{"both-complete", false},
		{"central-unreadable", true},
	} {
		t.Run(arm.name, func(t *testing.T) {
			t.Parallel()
			rig := newUnionRig(t, westIndexBody(t), centralIndexBody(t))
			rig.mu.Lock()
			rig.denied[receiptCenter] = arm.denyCentral
			rig.mu.Unlock()
			chain := codegraphsched.Chain{ID: rig.chain,
				Source: codegraphsched.Source{Repo: receiptRepo, RepositoryID: receiptRepoID, DefaultBranch: "main", Test: true},
				Engine: codegraphsched.Engine{Hash: receiptEngine, Release: "v1.2.3", Settings: map[string]string{}, State: codegraphsched.Active, Test: true},
			}
			states, err := rig.backend.ReadState(t.Context(), chain)
			if !arm.denyCentral {
				if err != nil {
					t.Errorf("ReadState of two complete indexes = %v, want no error", err)
				}
				if err := rig.scheduler.Repair(t.Context()); err != nil && strings.Contains(err.Error(), "index-unreadable") {
					t.Errorf("Repair error %q gives an index-unreadable reason for complete reads", err)
				}
				return
			}
			central := "us-central1: index-unreadable: gs://" + receiptCenter + "/" + rig.indexName
			if err == nil || !strings.HasPrefix(err.Error(), central) {
				t.Fatalf("ReadState with Central's index refused = %v, want an error that starts %q", err, central)
			}
			if strings.Contains(err.Error(), "us-west1") || strings.Contains(err.Error(), "gs://"+receiptWest+"/") {
				t.Errorf("ReadState error %q gives a reason for West's complete read", err)
			}
			if !states[0].Readable || states[0].Newest == nil || states[0].Newest.Generation != receiptGenWest {
				t.Errorf("West state = %+v, want readable with newest %s", states[0], receiptGenWest)
			}
			if err := rig.scheduler.Repair(t.Context()); err != nil && (strings.Contains(err.Error(), "us-west1") || strings.Contains(err.Error(), "gs://"+receiptWest+"/")) {
				t.Errorf("Repair error %q gives a reason for West's complete read", err)
			}
		})
	}
}

func TestCodegraphSchedulerReadsAMisnamedIndexEntryAsAPartialIndex(t *testing.T) {
	t.Parallel()
	misnamed := unionEntry(receiptGenCenter, receiptCommit, unionCentralSequence, false)
	misnamed["manifest"].(map[string]any)["object"] = receiptIndexRoot + "generations/" + unionOtherGeneration + "/manifest.json"
	rig := newUnionRig(t, westIndexBody(t), unionIndexBody(t, nil, misnamed))
	states, err := rig.backend.ReadState(t.Context(), rig.observedChain())
	if want := "us-central1: " + rig.partialReason(receiptCenter); err == nil || err.Error() != want {
		t.Errorf("ReadState with a misnamed object in Central's index = %v, want exactly %q", err, want)
	}
	if states[1].Readable || states[1].Newest != nil {
		t.Errorf("Central state = %+v, want unreadable with no newest generation", states[1])
	}
	if !states[0].Readable || states[0].Newest == nil || states[0].Newest.Generation != receiptGenWest {
		t.Errorf("West state = %+v, want readable with newest %s", states[0], receiptGenWest)
	}
}

func TestCodegraphSchedulerReadsEachRegionalIndexOncePerObservation(t *testing.T) {
	t.Parallel()
	for _, arm := range []struct {
		name    string
		central func(*testing.T, ...string) []byte
	}{
		{"complete", centralIndexBody},
		{"cut-body", truncatedCentralIndexBody},
	} {
		t.Run(arm.name, func(t *testing.T) {
			t.Parallel()
			rig := newUnionRig(t, westIndexBody(t), arm.central(t, receiptGenWest))
			if _, err := rig.backend.ReadState(t.Context(), rig.observedChain()); err != nil {
				t.Logf("read state: %v", err)
			}
			if west, central, _ := rig.takeReads(); west != 1 || central != 1 {
				t.Errorf("one ReadState read West's index %d times and Central's %d times; want once each", west, central)
			}
			if err := rig.scheduler.Repair(t.Context()); err != nil {
				t.Logf("repair: %v", err)
			}
			rig.startedPredecessor()
			if west, central, observations := rig.takeReads(); observations == 0 || west != observations || central != observations {
				t.Errorf("Repair and a Tick made %d observations with %d reads of West's index and %d of Central's; want one read of each index per observation", observations, west, central)
			}
		})
	}
}

// Control: the withdraw Job's check that each regional index holds the withdrawal mark stays
// per bucket. Central's mark does not stand in for West's.
func TestCodegraphWithdrawJobStillChecksEachBucketForItsMark(t *testing.T) {
	t.Parallel()
	rig := newUnionRig(t, westIndexBody(t), centralIndexBody(t, receiptGenWest))
	ctx := t.Context()
	if err := rig.admin.Withdraw(ctx, receiptGenWest, true); err != nil {
		t.Fatal(err)
	}
	var name string
	for tick := 0; tick < 3 && name == ""; tick++ {
		if err := rig.scheduler.Tick(ctx); err != nil {
			t.Logf("tick: %v", err)
		}
		_ = rig.db.QueryRow(ctx, `select a.job_name from codegraph_attempts a join codegraph_runs r using (run_id)
			where r.test and r.kind = 'withdraw' and r.chain_id = $1 and a.job_created_at is not null
			order by a.attempt_number desc limit 1`, rig.chain).Scan(&name)
	}
	if name == "" {
		var dump string
		_ = rig.db.QueryRow(ctx, `select coalesce((select json_agg(w)::text from codegraph_withdrawals w), '') || ' RUNS ' ||
			coalesce((select json_agg(json_build_object('kind', r.kind, 'state', r.state, 'outcome', r.outcome, 'next', r.next_attempt_at))::text from codegraph_runs r), '') || ' ATTEMPTS ' ||
			coalesce((select json_agg(json_build_object('job', a.job_name, 'created', a.job_created_at, 'finished', a.finished_at, 'outcome', a.outcome))::text from codegraph_attempts a), '')`).Scan(&dump)
		t.Fatalf("the withdrawal of %s marked only in Central started no withdraw Job: %s", receiptGenWest, dump)
	}
	rig.ports.mu.Lock()
	rig.ports.results[name] = &codegraphsched.Result{Buckets: map[string]codegraphsched.BucketResult{"us-west1": {Result: "ok"}, "us-central1": {Result: "ok"}}}
	rig.ports.mu.Unlock()
	job := rig.ports.jobs[name]
	job.Finished = true
	rig.ports.jobs[name] = job
	if err := rig.scheduler.Tick(ctx); err != nil {
		t.Logf("tick: %v", err)
	}
	var outcome string
	var result *codegraphsched.Result
	if err := rig.db.QueryRow(ctx, `select outcome, result from codegraph_attempts where job_name = $1`, name).Scan(&outcome, &result); err != nil {
		t.Fatal(err)
	}
	if result == nil {
		t.Fatalf("withdraw Job %s settled no result (outcome %q)", name, outcome)
	}
	west, central := result.Buckets["us-west1"], result.Buckets["us-central1"]
	if west.Result != "unresolved" || west.Reason != "regional index lacks the withdrawal mark" || central.Result != "ok" || outcome != "withdrawal pending" {
		t.Errorf("withdraw Job settled %q with West %+v and Central %+v; want West unresolved because only Central holds the mark", outcome, west, central)
	}
}
