package builder

import (
	"bytes"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"cloud.google.com/go/storage"
	"github.com/sjawhar/envoy/internal/codegraphbases"
	"google.golang.org/api/option"
)

func TestPruneKeepsRecentAndNewestOfUTCDays(t *testing.T) {
	fake, store := newPublicationStore(t)
	now := time.Date(2027, 1, 31, 12, 0, 0, 0, time.UTC)
	engine := publicationEngine()
	oldEngine := engine
	oldEngine.Settings = map[string]string{"CODEGRAPH_VALUE_REFS": "0"}
	const oldestRun = "d63667f7-34fb-4249-a705-23ca11d93397"
	const oldestTarget = "0123456789abcdef0123456789abcdef01234567"
	var entries []codegraphbases.Entry
	var wantKept []string
	var wantRetired []retirementWireEntry
	for i, tc := range []struct {
		created time.Time
		keep    bool
	}{
		{now.AddDate(0, 0, -31), false},
		{now.AddDate(0, 0, -30), false},
		{time.Date(2027, 1, 2, 0, 0, 0, 0, time.UTC), true},
		{time.Date(2027, 1, 27, 19, 0, 0, 0, time.FixedZone("minus five", -5*60*60)), false},
		{time.Date(2027, 1, 28, 23, 59, 0, 0, time.UTC), true},
		{now.Add(-49 * time.Hour), false},
		{now.Add(-48 * time.Hour), true},
		{now.Add(-47 * time.Hour), true},
		{now.Add(-time.Hour), true},
	} {
		fake.advance(tc.created.UTC())
		input := publicationEntry(i+1, i+1, tc.created)
		if i == 0 {
			input.Run, input.Commit = oldestRun, oldestTarget
		}
		entry := publishFixture(t, store, publicationWest, input, "fixture database")
		entries = append(entries, entry)
		if tc.keep {
			wantKept = append(wantKept, entry.Generation)
		} else {
			wantRetired = append(wantRetired, retirementWireEntry{
				Generation: input.Generation, RunSequence: input.RunSequence, LeftAt: now, Run: input.Run, Commit: input.Commit,
			})
		}
	}
	index := codegraphbases.Index{Engine: oldEngine, Entries: entries, Withdrawn: []string{entries[0].Generation}, Retired: []codegraphbases.RetiredEntry{}}
	fake.putJSON(publicationWest, publicationIndex(engine), index, now)

	if err := Prune(t.Context(), store, publicationWest, publicationRepo, publicationRepositoryID, engine, now); err != nil {
		t.Fatal(err)
	}
	got := readPublicationIndex(t, store, publicationWest, engine)
	if ids := publicationIDs(got.Entries); !reflect.DeepEqual(ids, wantKept) {
		t.Fatalf("listed generations = %v, want %v", ids, wantKept)
	}
	if retired := readRetirementsFromWire(t, fake, engine); !reflect.DeepEqual(retired, wantRetired) {
		t.Fatalf("pruned tombstones = %+v, want %+v", retired, wantRetired)
	}
	if !reflect.DeepEqual(got.Withdrawn, index.Withdrawn) || !reflect.DeepEqual(got.Engine, oldEngine) {
		t.Fatalf("pruned index = %+v", got)
	}
}

func TestRetireRereadsAfterConcurrentWithdrawal(t *testing.T) {
	fake, store := newPublicationStore(t)
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	engine := publicationEngine()
	const run = "9203156a-3237-49f1-8992-76b6d969e253"
	const target = "fedcba9876543210fedcba9876543210fedcba98"
	input := publicationEntry(1, 1, now)
	input.Run, input.Commit = run, target
	entry := publishFixture(t, store, publicationWest, input, "old database")
	fake.beforeWrite(publicationWest, publicationIndex(engine), func() {
		if err := store.WithdrawFromExistingIndex(t.Context(), publicationWest, publicationRepo, publicationRepositoryID, engine, entry.Generation); err != nil {
			t.Errorf("concurrent withdrawal: %v", err)
		}
	})
	if err := Retire(t.Context(), store, publicationWest, publicationRepo, publicationRepositoryID, engine, now); err != nil {
		t.Fatal(err)
	}
	index := readPublicationIndex(t, store, publicationWest, engine)
	wantRetired := []retirementWireEntry{{Generation: input.Generation, RunSequence: 1, LeftAt: now, Run: run, Commit: target}}
	if retired := readRetirementsFromWire(t, fake, engine); !reflect.DeepEqual(retired, wantRetired) {
		t.Fatalf("retired tombstones = %+v, want %+v", retired, wantRetired)
	}
	if len(index.Entries) != 0 || !reflect.DeepEqual(index.Withdrawn, []string{entry.Generation}) {
		t.Fatalf("retired index = %+v", index)
	}
	if got := fake.preconditions(publicationWest, publicationIndex(engine)); got != 1 {
		t.Fatalf("retirement write conflicts = %d, want 1", got)
	}
	if err := Retire(t.Context(), store, publicationWest, publicationRepo, publicationRepositoryID, engine, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if retired := readRetirementsFromWire(t, fake, engine); !reflect.DeepEqual(retired, wantRetired) {
		t.Fatalf("retry changed retired tombstones from %+v to %+v", wantRetired, retired)
	}
}

// Retire never creates an index. The repository has an index for the engine in one bucket and
// none in the other. In the bucket without one, Retire fails, sends no write request and leaves
// the bucket as it was, and its error names neither repository content nor engine text. In the
// bucket with the index, Retire retires the listed generation as usual, which also shows that the
// write counter sees Retire's writes.
func TestRetireRefusesMissingIndexInOneBucket(t *testing.T) {
	fake, _ := newPublicationStore(t)
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	fake.advance(now)
	writes := map[string]*atomic.Int32{publicationWest: new(atomic.Int32), publicationCentral: new(atomic.Int32)}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(strings.TrimPrefix(r.URL.EscapedPath(), "/upload"), "/storage/v1/b/")
		bucket, _, _ := strings.Cut(path, "/")
		if counter := writes[bucket]; counter != nil && r.Method != http.MethodGet {
			counter.Add(1)
		}
		fake.serve(w, r)
	}))
	t.Cleanup(server.Close)
	client, err := codegraphbases.NewClient(t.Context(), option.WithEndpoint(server.URL+"/storage/v1/"), option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	store := &codegraphbases.Store{Client: client, Now: fake.now}

	const run = "9203156a-3237-49f1-8992-76b6d969e253"
	const listedCommit = "fedcba9876543210fedcba9876543210fedcba98"
	const plantedCommit = "c0ffee00c0ffee00c0ffee00c0ffee00c0ffee00"
	input := publicationEntry(1, 1, now)
	input.Run, input.Commit = run, listedCommit
	listed := publishFixture(t, store, publicationWest, input, "old database")
	engine := publicationEngine()
	engine.Release = "planted-engine-release"
	engine.Settings = map[string]string{"CODEGRAPH_PARSE_TIMEOUT_MS": "planted-engine-setting"}
	private := []string{"planted-private-path", "secret-file.ts", "unexpected token", plantedCommit, listedCommit, engine.Release, engine.Settings["CODEGRAPH_PARSE_TIMEOUT_MS"]}
	orphan := publicationGeneration(7)
	fake.put(publicationCentral, publicationObject(engine, orphan, "manifest.json"),
		[]byte(`{"commit":"`+plantedCommit+`","files":["planted-private-path/src/secret-file.ts"]}`), now)
	fake.put(publicationCentral, publicationObject(engine, orphan, "codegraph.db.zst"), []byte("planted-private-path/src/secret-file.ts: unexpected token"), now)
	centralBefore := fake.bucketObjects(publicationCentral)

	err = Retire(t.Context(), store, publicationCentral, publicationRepo, publicationRepositoryID, engine, now)
	if !errors.Is(err, storage.ErrObjectNotExist) {
		t.Fatalf("Retire in %s, which has no index, returned %v; want the index's absence", publicationCentral, err)
	}
	if got := writes[publicationCentral].Load(); got != 0 {
		t.Fatalf("Retire sent %d write requests to %s, which has no index; want none", got, publicationCentral)
	}
	if after := fake.bucketObjects(publicationCentral); !reflect.DeepEqual(after, centralBefore) {
		t.Fatalf("Retire changed %s, which has no index: %v -> %v", publicationCentral, slices.Sorted(maps.Keys(centralBefore)), slices.Sorted(maps.Keys(after)))
	}
	for _, text := range private {
		if strings.Contains(err.Error(), text) {
			t.Errorf("Retire's error names repository content or engine text %q: %v", text, err)
		}
	}

	westBefore := writes[publicationWest].Load()
	if err := Retire(t.Context(), store, publicationWest, publicationRepo, publicationRepositoryID, engine, now); err != nil {
		t.Fatalf("Retire in %s, which has the index: %v", publicationWest, err)
	}
	if writes[publicationWest].Load() == westBefore {
		t.Fatalf("the write counter saw no write from Retire in %s", publicationWest)
	}
	index := readPublicationIndex(t, store, publicationWest, engine)
	if len(index.Entries) != 0 || len(index.Retired) != 1 || index.Retired[0].Generation != listed.Generation {
		t.Fatalf("index in %s after Retire = %+v, want generation %s retired", publicationWest, index, listed.Generation)
	}
}

type retirementWireEntry struct {
	Generation  string    `json:"generation"`
	RunSequence int64     `json:"runSequence"`
	LeftAt      time.Time `json:"leftAt"`
	Run         string    `json:"run"`
	Commit      string    `json:"commit"`
}

func readRetirementsFromWire(t *testing.T, fake *publicationStorage, engine codegraphbases.Engine) []retirementWireEntry {
	t.Helper()
	key := publicationIndex(engine)
	object, exists := fake.object(publicationWest, key)
	if !exists {
		t.Fatalf("missing stored index %s", key)
	}
	var index struct {
		Retired []retirementWireEntry `json:"retired"`
	}
	if err := json.Unmarshal(object.body, &index); err != nil {
		t.Fatalf("decode stored index %s: %v", key, err)
	}
	return index.Retired
}

// Verification case c-r7-retention: a fake bucket applies the lifecycle rules that the CodeGraph
// base buckets are declared with (testdata/codegraph-bases-lifecycle.json), for the production
// and for the test buckets, over a span of days past the age of every rule. Bucket gc must keep
// the quiet newest base while the rules expire run results. The last arm adds one rule that
// deletes under the generations prefix and must lose the quiet base: it shows that the fake
// applies the rule set it is given.
func TestBucketGCKeepsQuietNewestAndHonorsBothGraces(t *testing.T) {
	active := publicationEngine()
	generationPrefix := publicationEnginePrefix + active.Hash + "/generations/"
	production := loadLifecycleRules(t, "production")
	for _, tc := range []struct {
		name      string
		rules     []publicationLifecycleRule
		quietLost bool
	}{
		{name: "production", rules: production},
		{name: "test", rules: loadLifecycleRules(t, "test")},
		{name: "production and a generations rule", quietLost: true, rules: append(slices.Clone(production),
			publicationLifecycleRule{ageDays: lifecycleRunAge(t, production), prefixes: []string{generationPrefix}})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runAge := lifecycleRunAge(t, tc.rules)
			var span int64
			for _, rule := range tc.rules {
				span = max(span, rule.ageDays+10)
			}
			fake, store := newPublicationStore(t)
			now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
			retired := codegraphbases.Engine{Hash: strings.Repeat("d", 64), Release: active.Release, Settings: active.Settings}
			preparing := codegraphbases.Engine{Hash: strings.Repeat("e", 64), Release: active.Release, Settings: active.Settings}
			if err := store.InitializeIndex(t.Context(), publicationWest, publicationRepo, publicationRepositoryID, preparing); err != nil {
				t.Fatal(err)
			}
			preparingKey := publicationIndex(preparing)
			originalIndex, exists := fake.object(publicationWest, preparingKey)
			if !exists || originalIndex.generation <= 0 {
				t.Fatal("preparing engine has no initialized index")
			}
			originalBytes := bytes.Clone(originalIndex.body)
			fake.advance(now.Add(-72 * time.Hour))
			quiet := publishFixture(t, store, publicationWest, publicationEntry(1, 1, fake.now()), "quiet database")
			fake.seedEntry(t, publicationWest, retired, publicationEntry(2, 1, fake.now()))
			retiredObject := publicationObject(retired, publicationGeneration(2), "manifest.json")
			fake.advance(now)
			if err := Retire(t.Context(), store, publicationWest, publicationRepo, publicationRepositoryID, retired, now); err != nil {
				t.Fatal(err)
			}
			orphan := publicationObject(active, publicationGeneration(3), "manifest.json")
			preparingOrphan := publicationObject(preparing, publicationGeneration(4), "codegraph.db.zst")
			run := publicationRunPrefix + active.Hash + "/one-job/" + fixturePodUID + ".json"
			for _, name := range []string{orphan, preparingOrphan, run} {
				fake.put(publicationWest, name, []byte("fixture"), now)
			}
			fake.setLifecycle(tc.rules)
			quietLost := false
			for day := int64(0); day <= span; day++ {
				passAt := now.AddDate(0, 0, int(day))
				fake.advance(passAt)
				for _, engine := range []codegraphbases.Engine{active, retired, preparing} {
					if _, err := BucketGC(t.Context(), store, publicationWest, publicationRepo, publicationRepositoryID, engine, passAt); err != nil {
						t.Fatalf("day %d, engine %s: %v", day, engine.Hash, err)
					}
				}
				for _, name := range []string{retiredObject, orphan, preparingOrphan} {
					if _, exists := fake.object(publicationWest, name); exists != (day <= 1) {
						t.Fatalf("day %d: %s exists = %v", day, name, exists)
					}
				}
				index := readPublicationIndex(t, store, publicationWest, active)
				if ids := publicationIDs(index.Entries); !reflect.DeepEqual(ids, []string{quiet.Generation}) {
					t.Fatalf("day %d: kept generations %v", day, ids)
				}
				_, quietExists := fake.object(publicationWest, quiet.Manifest.Object)
				_, databaseExists := fake.object(publicationWest, quiet.Database.Object)
				if !quietExists || !databaseExists {
					quietLost = true
					break
				}
				if _, exists := fake.object(publicationWest, run); exists != (day < runAge) {
					t.Fatalf("day %d: run result exists = %v, want it until day %d, the age of the rule for runs/", day, exists, runAge)
				}
			}
			if quietLost != tc.quietLost {
				t.Fatalf("%s lifecycle rules over %d days: quiet base lost = %v", tc.name, span, quietLost)
			}
			currentIndex, exists := fake.object(publicationWest, preparingKey)
			if !exists || currentIndex.generation != originalIndex.generation || !bytes.Equal(currentIndex.body, originalBytes) {
				t.Fatalf("garbage collection changed the preparing index at %s", preparingKey)
			}
		})
	}
}

// lifecycleRunAge is the age in days of the rule in rules that names the run results' prefix.
func lifecycleRunAge(t *testing.T, rules []publicationLifecycleRule) int64 {
	t.Helper()
	for _, rule := range rules {
		if slices.Contains(rule.prefixes, "runs/") {
			return rule.ageDays
		}
	}
	t.Fatalf("no lifecycle rule names the prefix runs/ in %+v", rules)
	return 0
}

func TestBucketGCScopesConditionalDeleteToListedObjectVersion(t *testing.T) {
	fake, store := newPublicationStore(t)
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	engine := publicationEngine()
	old := now.Add(-48 * time.Hour)
	name := publicationObject(engine, publicationGeneration(1), "manifest.json")
	other := publicationEngine()
	other.Hash = strings.Repeat("d", 64)
	unrelated := []string{
		publicationIndex(engine),
		publicationObject(engine, publicationGeneration(1), "unrecognized.json"),
		publicationObject(engine, publicationGeneration(1), "nested/manifest.json"),
		publicationObject(other, publicationGeneration(1), "manifest.json"),
		"v1/github.com/example/widget/repositories/987654321/engines/" + engine.Hash + "/generations/" + publicationGeneration(1) + "/manifest.json",
		publicationRunPrefix + engine.Hash + "/other-job/" + fixturePodUID + ".json",
	}
	fake.putJSON(publicationWest, publicationIndex(engine), codegraphbases.Index{
		Engine: engine, Entries: []codegraphbases.Entry{}, Withdrawn: []string{}, Retired: []codegraphbases.RetiredEntry{},
	}, old)
	for _, object := range unrelated[1:] {
		fake.put(publicationWest, object, []byte("unrelated"), old)
	}
	fake.put(publicationWest, name, []byte("old orphan"), old)
	fake.beforeDelete(publicationWest, name, func() {
		fake.put(publicationWest, name, []byte("new version"), now)
	})
	remaining, err := BucketGC(t.Context(), store, publicationWest, publicationRepo, publicationRepositoryID, engine, now)
	if err != nil || remaining != 1 {
		t.Fatalf("BucketGC = (%d, %v), want one live generation object", remaining, err)
	}
	if obj, exists := fake.object(publicationWest, name); !exists || string(obj.body) != "new version" {
		t.Fatalf("replacement object = %+v, exists = %v", obj, exists)
	}
	if got := fake.preconditions(publicationWest, name); got != 1 {
		t.Fatalf("delete conflicts = %d, want 1", got)
	}
	for _, object := range unrelated {
		if _, exists := fake.object(publicationWest, object); !exists {
			t.Fatalf("garbage collection removed %s", object)
		}
	}
}

func TestBucketGCRefusesMissingIndex(t *testing.T) {
	fake, store := newPublicationStore(t)
	now := fake.now()
	engine := publicationEngine()
	name := publicationObject(engine, publicationGeneration(1), "manifest.json")
	old := fake.put(publicationWest, name, []byte("historical base"), now.Add(-48*time.Hour))
	if _, err := BucketGC(t.Context(), store, publicationWest, publicationRepo, publicationRepositoryID, engine, now); !errors.Is(err, storage.ErrObjectNotExist) {
		t.Fatalf("garbage collection accepted a missing index: %v", err)
	}
	if got, exists := fake.object(publicationWest, name); !exists || got.generation != old.generation {
		t.Fatal("garbage collection deleted a base without a readable index")
	}
}

func TestBucketGCRejectsInvalidChain(t *testing.T) {
	fake, store := newPublicationStore(t)
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	engine := publicationEngine()
	name := publicationObject(engine, publicationGeneration(1), "manifest.json")
	fake.put(publicationWest, name, []byte("old orphan"), now.Add(-48*time.Hour))
	if _, err := BucketGC(t.Context(), store, publicationWest, "github.com/../widget", publicationRepositoryID, engine, now); err == nil {
		t.Fatal("garbage collection accepted an invalid repository")
	}
	if _, exists := fake.object(publicationWest, name); !exists {
		t.Fatal("invalid repository removed a generation object")
	}
}

func TestInstallParentValidatesEachCandidate(t *testing.T) {
	for _, tc := range []struct {
		name            string
		mismatchedNames bool
		rawDigest       bool
		misCased        bool
		sibling         bool
		wantParent      bool
	}{
		{name: "canonical predecessor", wantParent: true},
		{name: "mismatched sibling", sibling: true, mismatchedNames: true, wantParent: true},
		{name: "mis-cased sibling", sibling: true, misCased: true, wantParent: true},
		{name: "mismatched predecessor", mismatchedNames: true},
		{name: "corrupt predecessor", rawDigest: true},
		{name: "mis-cased predecessor", misCased: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const database = "predecessor database contents"
			fake, store := newPublicationStore(t)
			engine := publicationEngine()
			if err := store.InitializeIndex(t.Context(), publicationCentral, publicationRepo, publicationRepositoryID, engine); err != nil {
				t.Fatalf("initialize healthy Central index: %v", err)
			}
			now := fake.now()
			old := now.Add(-48 * time.Hour)
			parent := publishFixture(t, store, publicationWest, publicationEntry(1, 1, old), database)
			sibling := publishFixture(t, store, publicationWest, publicationEntry(2, 2, old), "unrelated database")
			if tc.mismatchedNames {
				if tc.sibling {
					sibling.Generation = publicationGeneration(3)
				} else {
					parent.Manifest.Object = sibling.Manifest.Object
					parent.Database.Object = sibling.Database.Object
				}
			}
			if tc.rawDigest {
				parent.Raw.SHA256 = strings.Repeat("0", 64)
			}
			index := codegraphbases.Index{
				Engine: engine, Entries: []codegraphbases.Entry{parent},
				Withdrawn: []string{}, Retired: []codegraphbases.RetiredEntry{},
			}
			if tc.wantParent {
				index.Entries = append(index.Entries, sibling)
			}
			body, err := json.Marshal(index)
			if err != nil {
				t.Fatal(err)
			}
			if tc.misCased {
				rank := 1
				if tc.sibling {
					rank = 2
				}
				lower := []byte(`"withdrawn":false`)
				parts := bytes.Split(body, lower)
				if len(parts) <= rank {
					t.Fatal("fixture is missing the candidate's withdrawn flag")
				}
				parts[rank-1] = append(parts[rank-1], `"Withdrawn":false`...)
				parts[rank-1] = append(parts[rank-1], parts[rank]...)
				body = bytes.Join(append(parts[:rank], parts[rank+1:]...), lower)
			}
			fake.put(publicationWest, publicationIndex(engine), body, now)
			req := Request{
				Repo: publicationRepo, RepositoryID: publicationRepositoryID, Engine: engine,
				Buckets:     codegraphbases.BucketPair{"us-west1": publicationWest, "us-central1": publicationCentral},
				Predecessor: parent.Generation,
			}
			scratch, engineStore := t.TempDir(), t.TempDir()
			got, reasons, downloaded, err := installParent(t.Context(), store, req, scratch, engineStore)
			db := filepath.Join(engineStore, filepath.FromSlash(req.Repo), "bases", parent.Generation, "codegraph.db")
			indexName, nameErr := codegraphbases.IndexObjectName(req.Repo, req.RepositoryID, req.Engine.Hash)
			if nameErr != nil {
				t.Fatal(nameErr)
			}
			partial := "index-partial: gs://" + req.Buckets["us-west1"] + "/" + indexName
			if tc.wantParent {
				if err != nil || got == nil || got.Generation != parent.Generation || got.Bucket != "us-west1" || downloaded != parent.Database.Size {
					t.Errorf("installParent = (%+v, %d, %v), want downloaded west predecessor %s", got, downloaded, err, parent.Generation)
				}
				if installed, readErr := os.ReadFile(db); readErr != nil || string(installed) != database {
					t.Errorf("installed database = %q, %v, want %q", installed, readErr, database)
				}
				if tc.misCased && !slices.Equal(reasons, []string{partial}) {
					t.Errorf("reasons after the install = %q, want the line %q", reasons, partial)
				}
			} else {
				var failure *stageFailure
				isFailure := errors.As(err, &failure)
				if got != nil || downloaded != 0 || err == nil {
					t.Errorf("installParent = (%+v, %d, %v), want no parent", got, downloaded, err)
				}
				if tc.misCased {
					if !isFailure || failure.outcome != "parent-missing" || !slices.Contains(strings.Split(err.Error(), "\n"), partial) {
						t.Errorf("installParent error %v, want the parent-missing stage failure with the line %q", err, partial)
					}
				} else if isFailure {
					t.Errorf("installParent error %v is the %s stage failure, want a retryable refusal", err, failure.outcome)
				}
				if !errors.Is(err, codegraphbases.ErrObjectIntegrity) {
					t.Errorf("invalid predecessor error = %v, want object integrity failure", err)
				}
				if _, statErr := os.Stat(db); !errors.Is(statErr, os.ErrNotExist) {
					t.Errorf("invalid predecessor database state = %v, want absent", statErr)
				}
			}
			if stages, readErr := os.ReadDir(scratch); readErr != nil || len(stages) != 0 {
				t.Errorf("parent staging directories = %v, %v, want empty", stages, readErr)
			}
		})
	}
}

func TestRetentionRefusesCorruptIndexEntries(t *testing.T) {
	for _, tc := range []struct{ name, action, badGeneration string }{
		{"canonical", "collect", ""},
		{"malformed generation/collect", "collect", "../outside-staging"},
		{"malformed generation/retire", "retire", "../outside-staging"},
		{"malformed generation/withdraw", "withdraw", "../outside-staging"},
		{"substituted generation/collect", "collect", publicationGeneration(99)},
		{"substituted generation/retire", "retire", publicationGeneration(99)},
		{"substituted generation/withdraw", "withdraw", publicationGeneration(99)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake, store := newPublicationStore(t)
			now, engine := fake.now(), publicationEngine()
			old := now.Add(-48 * time.Hour)
			first := publishFixture(t, store, publicationWest, publicationEntry(1, 1, old), "first database")
			second := publishFixture(t, store, publicationWest, publicationEntry(2, 2, old), "second database")
			names := []string{first.Manifest.Object, first.Database.Object, second.Manifest.Object, second.Database.Object, publicationIndex(engine)}
			var deleteAttempts, writeAttempts atomic.Int64
			for _, name := range names[:4] {
				fake.beforeDelete(publicationWest, name, func() { deleteAttempts.Add(1) })
			}
			if tc.badGeneration != "" {
				second.Generation = tc.badGeneration
			}
			fake.putJSON(publicationWest, publicationIndex(engine), codegraphbases.Index{
				Engine: engine, Entries: []codegraphbases.Entry{first, second},
				Withdrawn: []string{}, Retired: []codegraphbases.RetiredEntry{},
			}, now)
			before := make(map[string]publicationStoredObject, len(names))
			for _, name := range names {
				obj, exists := fake.object(publicationWest, name)
				if !exists {
					t.Fatalf("fixture object %s is missing", name)
				}
				before[name] = obj
			}
			fake.beforeWrite(publicationWest, publicationIndex(engine), func() { writeAttempts.Add(1) })
			orphan := publicationObject(engine, publicationGeneration(4), "manifest.json")
			fake.put(publicationWest, orphan, []byte("expired orphan"), old)
			fake.beforeDelete(publicationWest, orphan, func() { deleteAttempts.Add(1) })
			ctx := t.Context()
			var err error
			switch tc.action {
			case "collect":
				_, err = BucketGC(ctx, store, publicationWest, publicationRepo, publicationRepositoryID, engine, now)
			case "retire":
				err = Retire(ctx, store, publicationWest, publicationRepo, publicationRepositoryID, engine, now)
			case "withdraw":
				err = store.WithdrawFromExistingIndex(ctx, publicationWest, publicationRepo, publicationRepositoryID, engine, first.Generation)
			}
			_, orphanExists := fake.object(publicationWest, orphan)
			if tc.badGeneration == "" {
				if err != nil || orphanExists || deleteAttempts.Load() != 1 {
					t.Errorf("canonical collection = %v, orphan exists = %v, deletes = %d, want one orphan delete", err, orphanExists, deleteAttempts.Load())
				}
			} else if !errors.Is(err, codegraphbases.ErrObjectIntegrity) || !orphanExists || deleteAttempts.Load() != 0 {
				t.Errorf("%s = %v, orphan exists = %v, delete attempts = %d, want integrity error and zero deletes", tc.action, err, orphanExists, deleteAttempts.Load())
			}
			if writeAttempts.Load() != 0 {
				t.Errorf("index write attempts = %d, want zero", writeAttempts.Load())
			}
			for name, previous := range before {
				after, exists := fake.object(publicationWest, name)
				if !exists || after.generation != previous.generation || !bytes.Equal(after.body, previous.body) {
					t.Errorf("%s changed protected object %s", tc.action, name)
				}
			}
		})
	}
}
