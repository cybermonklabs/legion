package builder

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"cloud.google.com/go/storage"
	"github.com/sjawhar/envoy/internal/codegraphbases"
)

func TestPruneKeepsRecentAndNewestOfUTCDays(t *testing.T) {
	fake, store := newPublicationStore(t)
	now := time.Date(2027, 1, 31, 12, 0, 0, 0, time.UTC)
	engine := publicationEngine()
	oldEngine := engine
	oldEngine.Settings = map[string]string{"CODEGRAPH_VALUE_REFS": "0"}
	var entries []codegraphbases.Entry
	var wantKept []string
	var wantRetired []codegraphbases.RetiredEntry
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
		entry := publishFixture(t, store, publicationWest, publicationEntry(i+1, i+1, tc.created), "fixture database")
		entries = append(entries, entry)
		if tc.keep {
			wantKept = append(wantKept, entry.Generation)
		} else {
			wantRetired = append(wantRetired, codegraphbases.RetiredEntry{Generation: entry.Generation, RunSequence: entry.RunSequence, LeftAt: now})
		}
	}
	index := codegraphbases.Index{
		Engine: oldEngine, Entries: entries, Withdrawn: []string{entries[0].Generation}, Retired: []codegraphbases.RetiredEntry{},
	}
	fake.putJSON(publicationWest, publicationIndex(engine), index, now)

	if err := Prune(t.Context(), store, publicationWest, publicationRepo, publicationRepositoryID, engine, now); err != nil {
		t.Fatal(err)
	}
	got := readPublicationIndex(t, store, publicationWest, engine)
	if ids := publicationIDs(got.Entries); !reflect.DeepEqual(ids, wantKept) {
		t.Fatalf("listed generations = %v, want %v", ids, wantKept)
	}
	if !reflect.DeepEqual(got.Retired, wantRetired) || !reflect.DeepEqual(got.Withdrawn, index.Withdrawn) || !reflect.DeepEqual(got.Engine, engine) {
		t.Fatalf("pruned index = %+v", got)
	}
}

func TestRetireRereadsAfterConcurrentWithdrawal(t *testing.T) {
	fake, store := newPublicationStore(t)
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	engine := publicationEngine()
	entry := publishFixture(t, store, publicationWest, publicationEntry(1, 1, now), "old database")
	fake.beforeWrite(publicationWest, publicationIndex(engine), func() {
		if err := store.Withdraw(t.Context(), publicationWest, publicationRepo, publicationRepositoryID, engine, entry.Generation); err != nil {
			t.Errorf("concurrent withdrawal: %v", err)
		}
	})
	if err := Retire(t.Context(), store, publicationWest, publicationRepo, publicationRepositoryID, engine, now); err != nil {
		t.Fatal(err)
	}
	index := readPublicationIndex(t, store, publicationWest, engine)
	wantRetired := []codegraphbases.RetiredEntry{{Generation: entry.Generation, RunSequence: entry.RunSequence, LeftAt: now}}
	if len(index.Entries) != 0 || !reflect.DeepEqual(index.Retired, wantRetired) || !reflect.DeepEqual(index.Withdrawn, []string{entry.Generation}) {
		t.Fatalf("retired index = %+v", index)
	}
	if got := fake.preconditions(publicationWest, publicationIndex(engine)); got != 1 {
		t.Fatalf("retirement write conflicts = %d, want 1", got)
	}
	if err := Retire(t.Context(), store, publicationWest, publicationRepo, publicationRepositoryID, engine, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if got := readPublicationIndex(t, store, publicationWest, engine).Retired; !reflect.DeepEqual(got, wantRetired) {
		t.Fatalf("retry reset retirement time: %v", got)
	}
}

func TestBucketGCKeepsQuietNewestAndHonorsBothGraces(t *testing.T) {
	active := publicationEngine()
	generationPrefix := publicationEnginePrefix + active.Hash + "/generations/"
	for _, lifecyclePrefix := range []string{"runs/", generationPrefix} {
		t.Run(lifecyclePrefix, func(t *testing.T) {
			fake, store := newPublicationStore(t)
			now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
			retired := codegraphbases.Engine{Hash: strings.Repeat("d", 64), Release: active.Release, Settings: active.Settings}
			preparing := codegraphbases.Engine{Hash: strings.Repeat("e", 64), Release: active.Release, Settings: active.Settings}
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
			fake.lifecycle.Rules[0].Condition.MatchesPrefix = []string{lifecyclePrefix}
			quietLost := false
			for day := 0; day <= 100; day++ {
				passAt := now.AddDate(0, 0, day)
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
				if _, exists := fake.object(publicationWest, run); exists != (lifecyclePrefix != "runs/" || day < 90) {
					t.Fatalf("day %d: run result exists = %v", day, exists)
				}
			}
			if quietLost != (lifecyclePrefix == generationPrefix) {
				t.Fatalf("lifecycle prefix %q: quiet base lost = %v", lifecyclePrefix, quietLost)
			}
			_, _, err := store.ReadIndex(t.Context(), publicationWest, publicationRepo, publicationRepositoryID, preparing.Hash)
			if !errors.Is(err, storage.ErrObjectNotExist) {
				t.Fatalf("garbage collection of an unlisted engine created an index: %v", err)
			}
		})
	}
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
