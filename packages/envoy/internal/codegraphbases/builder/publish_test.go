package builder

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"cloud.google.com/go/storage"
	"github.com/sjawhar/envoy/internal/codegraphbases"
	"github.com/sjawhar/envoy/internal/codegraphbases/jobspec"
	"google.golang.org/api/googleapi"
)

func TestPublicationInterruptedPodsAndLateRun(t *testing.T) {
	fake, store := newPublicationStore(t)
	engine := publicationEngine()
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	fake.advance(now)
	for _, bucket := range []string{publicationWest, publicationCentral} {
		t.Run(bucket, func(t *testing.T) {
			if err := store.InitializeIndex(t.Context(), bucket, publicationRepo, publicationRepositoryID, engine); err != nil {
				t.Fatal(err)
			}
			for sequence := 1; sequence <= 2; sequence++ {
				stopped := publicationEntry(2*sequence-1, sequence, now)
				stoppedCommit := stopped.Commit
				leftover := publicationObject(engine, stopped.Generation, "manifest.json")
				database := publicationObject(engine, stopped.Generation, "codegraph.db.zst")
				beforeIndex, exists := fake.object(bucket, publicationIndex(engine))
				if !exists {
					t.Fatal("publication fixture has no canonical index")
				}
				stop, cancel := context.WithCancel(t.Context())
				defer cancel()
				fake.beforeWrite(bucket, database, func() {
					if _, exists := fake.object(bucket, leftover); !exists {
						t.Error("the first generation object was absent when the pod stopped")
					}
					cancel()
				})
				result, _, err := store.PublishPreparedGeneration(stop, bucket, publicationRepo, engine, stopped, preparePublicationFixture(t, stopped, "first pod bytes"), nil)
				if !errors.Is(err, context.Canceled) || result != "upload" {
					t.Fatalf("stopped publication = (%q, %v), want upload canceled", result, err)
				}
				before, exists := fake.object(bucket, leftover)
				if !exists {
					t.Fatal("interrupted publication left no manifest")
				}
				afterIndex, exists := fake.object(bucket, publicationIndex(engine))
				if !exists || afterIndex.generation != beforeIndex.generation || !bytes.Equal(afterIndex.body, beforeIndex.body) {
					t.Fatal("interrupted publication changed the canonical index")
				}
				result, _, err = store.PublishPreparedGeneration(t.Context(), bucket, publicationRepo, engine, stopped, preparePublicationFixture(t, stopped, "different retry bytes"), nil)
				var collision *googleapi.Error
				if result != "upload" || !errors.As(err, &collision) || collision.Code != 412 {
					t.Fatalf("reusing the first pod's name = (%q, %v), want an immutable-write collision", result, err)
				}
				retry := publicationEntry(2*sequence, sequence, now.Add(time.Duration(sequence)*time.Minute))
				retry.Commit = stoppedCommit
				publishFixture(t, store, bucket, retry, "different retry bytes")
				if after, exists := fake.object(bucket, leftover); !exists || before.generation != after.generation {
					t.Fatalf("retry replaced the earlier pod's object: %+v -> %+v", before, after)
				}
				entries := readPublicationIndex(t, store, bucket, engine).Entries
				if len(entries) != sequence || entries[sequence-1].Generation != retry.Generation || entries[sequence-1].Run != stopped.Run {
					t.Fatalf("retry index = %+v", entries)
				}
			}
			late := publicationEntry(5, 3, now.Add(3*time.Minute))
			next := publicationEntry(6, 4, now.Add(4*time.Minute))
			nextPrepared := preparePublicationFixture(t, next, "newer run")
			fake.beforeWrite(bucket, publicationIndex(engine), func() {
				result, _, err := store.PublishPreparedGeneration(t.Context(), bucket, publicationRepo, engine, next, nextPrepared, nil)
				if err != nil || result != "ok" {
					t.Errorf("newer run publication = (%q, %v)", result, err)
				}
			})
			result, _, err := store.PublishPreparedGeneration(t.Context(), bucket, publicationRepo, engine, late, preparePublicationFixture(t, late, "older run"), nil)
			if err != nil || result != "superseded" {
				t.Fatalf("late publication = (%q, %v), want superseded", result, err)
			}
			want := []string{publicationGeneration(2), publicationGeneration(4), next.Generation}
			if ids := publicationIDs(readPublicationIndex(t, store, bucket, engine).Entries); !reflect.DeepEqual(ids, want) {
				t.Fatalf("late publication moved index to %v, want %v", ids, want)
			}
			if got := fake.preconditions(bucket, publicationIndex(engine)); got != 1 {
				t.Fatalf("index write conflicts = %d, want 1", got)
			}
			equal := publicationEntry(7, 4, now.Add(5*time.Minute))
			result, _, err = store.PublishPreparedGeneration(t.Context(), bucket, publicationRepo, engine, equal, preparePublicationFixture(t, equal, "different target, equal sequence"), nil)
			if result != "upload" || err == nil || !strings.Contains(err.Error(), "run sequence 4 cannot append after listed sequence 4") {
				t.Fatalf("equal-sequence publication = (%q, %v), want a reported sequence refusal", result, err)
			}
			for _, leaf := range []string{"manifest.json", "codegraph.db.zst"} {
				if _, exists := fake.object(bucket, publicationObject(engine, equal.Generation, leaf)); exists {
					t.Errorf("equal-sequence publication wrote %s", leaf)
				}
			}
			if ids := publicationIDs(readPublicationIndex(t, store, bucket, engine).Entries); !reflect.DeepEqual(ids, want) {
				t.Fatalf("equal-sequence publication moved index to %v, want %v", ids, want)
			}
			for _, at := range []time.Time{now.Add(24 * time.Hour), now.Add(24*time.Hour + time.Second)} {
				if _, err := BucketGC(t.Context(), store, bucket, publicationRepo, publicationRepositoryID, engine, at); err != nil {
					t.Fatal(err)
				}
				for _, id := range []int{1, 3, 5} {
					name := publicationObject(engine, publicationGeneration(id), "manifest.json")
					if _, exists := fake.object(bucket, name); exists != at.Equal(now.Add(24*time.Hour)) {
						t.Fatalf("unlisted object %s at %v exists = %v", name, at, exists)
					}
				}
			}
		})
	}
}

func TestAppendedGenerationKeepsSuccessWhenPruningFails(t *testing.T) {
	t.Parallel()
	fake, store := newPublicationStore(t)
	engine := publicationEngine()
	old := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	fake.advance(old)
	publishFixture(t, store, publicationWest, publicationEntry(1, 1, old), "old base")
	target := publicationEntry(2, 2, old.Add(time.Minute))
	indexName := publicationIndex(engine)
	fake.beforeWrite(publicationWest, indexName, func() {
		fake.beforeWrite(publicationWest, indexName, func() { fake.refuseWrite(publicationWest, indexName) })
	})
	var diag bytes.Buffer
	b := jobStorage{store: store, request: Request{Repo: publicationRepo, RepositoryID: publicationRepositoryID, Engine: engine}, stderr: &diag}
	prepared := preparePublicationFixture(t, target, "appended base")
	result, written, err := b.publish(t.Context(), publicationWest, "example-build", fixturePodUID, preparedBuild{entry: target, generation: prepared})
	if err != nil || result.Result != "ok" || result.Entry != target.Generation || written <= 0 {
		t.Errorf("completed append reported as %+v, %d bytes, %v", result, written, err)
	}
	if got := readPublicationIndex(t, store, publicationWest, engine).Entries; len(got) != 2 || got[1].Generation != target.Generation {
		t.Fatalf("fixture failed to append the target before pruning: %+v", got)
	}
	if !strings.Contains(diag.String(), "prune") || !strings.Contains(diag.String(), publicationWest) {
		t.Errorf("retention failure missing from diagnostics: %q", &diag)
	}
}

func TestPublicationWritesParseTraceForThePod(t *testing.T) {
	t.Parallel()
	fake, store := newPublicationStore(t)
	engine := publicationEngine()
	b := jobStorage{store: store, request: Request{Repo: publicationRepo, RepositoryID: publicationRepositoryID, Engine: engine}, stderr: io.Discard}
	base := publishFixture(t, store, publicationWest, publicationEntry(1, 1, fake.now()), "parent base")
	entry := publicationEntry(2, 2, fake.now())
	entry.Kind = string(jobspec.Update)
	entry.Run = "cgb-update-2"
	entry.Parent = &base.Generation
	trace := filepath.Join(t.TempDir(), "trace.zst")
	const traceBytes = "fixture compressed trace"
	if err := os.WriteFile(trace, []byte(traceBytes), 0600); err != nil {
		t.Fatal(err)
	}
	const jobName = "example-update"
	ops := b.operations(jobspec.Update, entry.Generation, jobName, fixturePodUID)
	result, _, err := ops.publish(t.Context(), publicationWest, preparedBuild{
		entry: entry, generation: preparePublicationFixture(t, entry, "delta base"), trace: trace,
	})
	if err != nil || result.Result != "ok" || result.Entry != entry.Generation {
		t.Fatalf("publication result = %+v, %v", result, err)
	}
	name := publicationRunPrefix + engine.Hash + "/example-update/" + fixturePodUID + ".parse-trace.zst"
	object, ok := fake.object(publicationWest, name)
	if !ok || string(object.body) != traceBytes {
		t.Fatalf("trace at %s = %q, exists = %v", name, object.body, ok)
	}
}

func TestSkippedPublicationLeavesIndexUntouched(t *testing.T) {
	t.Parallel()
	fake, store := newPublicationStore(t)
	engine := publicationEngine()
	old := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	publishFixture(t, store, publicationWest, publicationEntry(1, 1, old), "old base")
	head := publishFixture(t, store, publicationWest, publicationEntry(2, 2, old.Add(time.Minute)), "current base")
	before, ok := fake.object(publicationWest, publicationIndex(engine))
	if !ok {
		t.Fatal("fixture has no index")
	}
	b := jobStorage{store: store, request: Request{Repo: publicationRepo, RepositoryID: publicationRepositoryID, Engine: engine}, stderr: &bytes.Buffer{}}
	target := publicationEntry(3, 3, old.Add(2*time.Minute))
	target.Commit = head.Commit
	prepared := preparePublicationFixture(t, target, "recreated base")
	result, written, err := b.publish(t.Context(), publicationWest, "example-build", fixturePodUID, preparedBuild{entry: target, generation: prepared})
	if err != nil || result.Result != "skipped" || result.Entry != "" || written != 0 {
		t.Fatalf("unchanged target reported as %+v, %d bytes, %v", result, written, err)
	}
	after, ok := fake.object(publicationWest, publicationIndex(engine))
	if !ok || after.generation != before.generation {
		t.Fatalf("unchanged target rewrote the index: %d to %d", before.generation, after.generation)
	}
}

func TestPublicationUnchangedHeadRequiresUsableNamedGenerations(t *testing.T) {
	for _, scenario := range []string{"usable", "withdrawn", "lost named database"} {
		t.Run(scenario, func(t *testing.T) {
			fake, store := newPublicationStore(t)
			engine := publicationEngine()
			now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
			head := publishFixture(t, store, publicationWest, publicationEntry(1, 1, now), "head")
			newEntry := publicationEntry(2, 2, now.Add(time.Minute))
			newEntry.Commit = head.Commit
			want := "ok"
			switch scenario {
			case "usable":
				want = "skipped"
			case "withdrawn":
				if err := store.WithdrawFromExistingIndex(t.Context(), publicationWest, publicationRepo, publicationRepositoryID, engine, head.Generation); err != nil {
					t.Fatal(err)
				}
			case "lost named database":
				fake.put(publicationWest, head.Database.Object, make([]byte, int(head.Database.Size)), now)
			}
			result, _, err := store.PublishPreparedGeneration(t.Context(), publicationWest, publicationRepo, engine, newEntry, preparePublicationFixture(t, newEntry, "rebuilt head"), nil)
			if err != nil || result != want {
				t.Fatalf("unchanged head publication = (%q, %v), want %q", result, err, want)
			}
			wantIDs := []string{head.Generation}
			if want == "ok" {
				wantIDs = append(wantIDs, newEntry.Generation)
			}
			if got := publicationIDs(readPublicationIndex(t, store, publicationWest, engine).Entries); !reflect.DeepEqual(got, wantIDs) {
				t.Fatalf("listed generations = %v, want %v", got, wantIDs)
			}
			name := publicationObject(engine, newEntry.Generation, "manifest.json")
			if _, exists := fake.object(publicationWest, name); exists != (want == "ok") {
				t.Fatalf("replacement manifest exists = %v for %q", exists, result)
			}
		})
	}
}

func TestPublicationRereadsWithdrawalOnFirstIndexWrite(t *testing.T) {
	fake, store := newPublicationStore(t)
	engine := publicationEngine()
	entry := publicationEntry(1, 1, fake.now())
	if err := store.InitializeIndex(t.Context(), publicationWest, publicationRepo, publicationRepositoryID, engine); err != nil {
		t.Fatal(err)
	}
	fake.beforeWrite(publicationWest, publicationIndex(engine), func() {
		if err := store.WithdrawFromExistingIndex(t.Context(), publicationWest, publicationRepo, publicationRepositoryID, engine, entry.Generation); err != nil {
			t.Errorf("withdraw before first publication: %v", err)
		}
	})
	written := publishFixture(t, store, publicationWest, entry, "database")
	index := readPublicationIndex(t, store, publicationWest, engine)
	if !written.Withdrawn || len(index.Entries) != 1 || !index.Entries[0].Withdrawn || !reflect.DeepEqual(index.Withdrawn, []string{entry.Generation}) {
		t.Fatalf("racing publication lost the withdrawal: entry = %+v, index = %+v", written, index)
	}
	if got := fake.preconditions(publicationWest, publicationIndex(engine)); got != 1 {
		t.Fatalf("first index write conflicts = %d, want 1", got)
	}
}

func TestPublicationStampsTheWinningIndexAfterPreconditionFailure(t *testing.T) {
	t.Parallel()
	fake, store := newPublicationStore(t)
	engine := publicationEngine()
	indexName := publicationEnginePrefix + engine.Hash + "/index.json"
	first := time.Date(2027, 1, 1, 5, 0, 0, 0, time.FixedZone("fixture west", -7*60*60))
	fake.advance(first)
	entry := publicationEntry(2, 2, first.Add(-time.Hour).UTC())
	// A withdrawal creates no index (spec v32 line 516), so the chain is initialized first and the
	// withdrawal wins the race against the publication's index append.
	if err := store.InitializeIndex(t.Context(), publicationWest, publicationRepo, publicationRepositoryID, engine); err != nil {
		t.Fatal(err)
	}
	fake.beforeWrite(publicationWest, indexName, func() {
		if err := store.WithdrawFromExistingIndex(t.Context(), publicationWest, publicationRepo, publicationRepositoryID, engine, publicationGeneration(1)); err != nil {
			t.Errorf("concurrent index write: %v", err)
		}
		fake.advance(first.Add(time.Second))
	})

	written := publishFixture(t, store, publicationWest, entry, "database")
	if got := fake.preconditions(publicationWest, indexName); got != 1 {
		t.Fatalf("index write conflicts = %d, want 1", got)
	}
	latest, ok := fake.object(publicationWest, indexName)
	if !ok {
		t.Fatalf("no stored index at %s", indexName)
	}
	var payload struct {
		Entries []struct {
			Generation  string `json:"generation"`
			PublishedAt string `json:"publishedAt"`
		} `json:"entries"`
	}
	if err := json.Unmarshal(latest.body, &payload); err != nil {
		t.Fatal(err)
	}
	const want = "2027-01-01T12:00:01Z"
	if len(payload.Entries) != 1 || payload.Entries[0].Generation != entry.Generation || payload.Entries[0].PublishedAt != want ||
		written.PublishedAt.Format(time.RFC3339Nano) != want {
		t.Fatalf("stored index = %s, returned time = %v, want %s for %s", latest.body, written.PublishedAt, want, entry.Generation)
	}
}

func TestPublicationSourcesRevisionRaceThenEqualAndDelayedList(t *testing.T) {
	fake, store := newPublicationStore(t)
	name := "v1/sources.json"
	publish := func(revision int64, branch string) (bool, error) {
		list := codegraphbases.Sources{Revision: revision}
		if branch != "" {
			list.Sources = []codegraphbases.Source{{Repo: publicationRepo, RepositoryID: publicationRepositoryID, DefaultBranch: branch}}
		}
		return store.PublishSources(t.Context(), publicationWest, list)
	}
	if changed, err := publish(3, "main"); !changed || err != nil {
		t.Fatalf("initial list publication = (%v, %v)", changed, err)
	}
	fake.beforeWrite(publicationWest, name, func() {
		if changed, err := publish(5, "revision-five"); !changed || err != nil {
			t.Errorf("newer list publication = (%v, %v)", changed, err)
		}
	})
	for _, revision := range []int64{4, 5, 4} {
		if changed, err := publish(revision, "delayed-revision"); changed || err != nil {
			t.Fatalf("revision %d replaced the current list: (%v, %v)", revision, changed, err)
		}
	}
	list, _, err := store.ReadSources(t.Context(), publicationWest)
	if err != nil || list.Revision != 5 || len(list.Sources) != 1 || list.Sources[0].DefaultBranch != "revision-five" ||
		list.Sources[0].RepositoryID != publicationRepositoryID {
		t.Fatalf("current list = %+v, %v", list, err)
	}
	if got := fake.preconditions(publicationWest, name); got != 1 {
		t.Fatalf("sources list write conflicts = %d, want 1", got)
	}
	if changed, err := publish(6, ""); !changed || err != nil {
		t.Fatalf("empty list publication = (%v, %v)", changed, err)
	}
	list, _, err = store.ReadSources(t.Context(), publicationWest)
	if err != nil || list.Revision != 6 || len(list.Sources) != 0 {
		t.Fatalf("empty list = %+v, %v", list, err)
	}
}

func TestIndexInitializationCreatesEmptyOrKeepsConcurrentHistory(t *testing.T) {
	for _, concurrentHistory := range []bool{false, true} {
		name := "empty"
		if concurrentHistory {
			name = "concurrent_history"
		}
		t.Run(name, func(t *testing.T) {
			fake, store := newPublicationStore(t)
			engine := publicationEngine()
			key := publicationIndex(engine)
			previous := publicationGeneration(1)
			var history publicationStoredObject
			if concurrentHistory {
				fake.beforeWrite(publicationWest, key, func() {
					fake.putJSON(publicationWest, key, codegraphbases.Index{
						Engine: engine, Entries: []codegraphbases.Entry{}, Withdrawn: []string{previous},
						Retired: []codegraphbases.RetiredEntry{{Generation: previous, RunSequence: 41, LeftAt: fake.now()}},
					}, fake.now())
					history, _ = fake.object(publicationWest, key)
				})
			}

			backend := jobStorage{store: store, request: Request{
				Repo: publicationRepo, RepositoryID: publicationRepositoryID, Engine: engine,
			}, stderr: io.Discard}
			ops := backend.operations(jobspec.Kind("initialize-index"), "", "", "")
			if err := ops.maintain(t.Context(), publicationWest); err != nil {
				t.Fatal(err)
			}
			index, version, err := store.ReadIndex(t.Context(), publicationWest, publicationRepo, publicationRepositoryID, engine.Hash)
			if err != nil || version <= 0 {
				t.Fatalf("initializer did not establish a readable index: version %d, error %v", version, err)
			}
			if len(index.Entries) != 0 || index.Engine.Hash != engine.Hash {
				t.Fatalf("unexpected initialized index: %+v", index)
			}
			if concurrentHistory {
				observed, _ := fake.object(publicationWest, key)
				if version != history.generation || !bytes.Equal(observed.body, history.body) ||
					fake.preconditions(publicationWest, key) != 1 {
					t.Fatal("initialize-index did not refuse overwriting concurrent index history")
				}
			} else if len(index.Retired) != 0 || len(index.Withdrawn) != 0 {
				t.Fatalf("fresh index carried history: %+v", index)
			}
		})
	}
}

func TestIndexInitializationRefusesMissingIndexWithSeedHistory(t *testing.T) {
	engine := publicationEngine()
	otherEngine := strings.Repeat("e", 64)
	seeded := publicationGeneration(7)
	for _, tc := range []struct {
		name         string
		engineHash   string
		repositoryID int64
		refused      bool
		integrity    bool
	}{
		{name: "seed_receipt", engineHash: engine.Hash, repositoryID: publicationRepositoryID, refused: true},
		{name: "foreign_receipt", engineHash: engine.Hash, repositoryID: publicationRepositoryID + 1, refused: true, integrity: true},
		{name: "other_engine_receipt", engineHash: otherEngine, repositoryID: publicationRepositoryID},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake, store := newPublicationStore(t)
			receipt := publicationEnginePrefix + tc.engineHash + "/seed-receipts/" + seeded + ".json"
			body, err := json.Marshal(map[string]any{
				"repo": publicationRepo, "repositoryId": tc.repositoryID, "engine": tc.engineHash, "generation": seeded,
			})
			if err != nil {
				t.Fatal(err)
			}
			fake.put(publicationWest, receipt, body, fake.now())
			backend := jobStorage{store: store, request: Request{
				Repo: publicationRepo, RepositoryID: publicationRepositoryID, Engine: engine,
			}, stderr: io.Discard}
			err = backend.operations(jobspec.InitializeIndex, "", "", "").maintain(t.Context(), publicationWest)
			_, indexed := fake.object(publicationWest, publicationIndex(engine))
			if !tc.refused {
				if err != nil || !indexed {
					t.Fatalf("a receipt outside the chain blocked initialization: indexed=%t error=%v", indexed, err)
				}
				return
			}
			if err == nil || indexed || !strings.Contains(err.Error(), "gs://"+publicationWest+"/"+receipt) ||
				errors.Is(err, codegraphbases.ErrObjectIntegrity) != tc.integrity {
				t.Fatalf("initialize-index beside %s: indexed=%t error=%v, want a refusal naming the receipt (integrity %t)", tc.name, indexed, err, tc.integrity)
			}
		})
	}
}

// Ruling 104: an index lost after a fixture seeded its chain must not come back empty. Each fixture
// publication leaves a create-only seed receipt in each bucket, also in a bucket that already lists
// the generation, so initialize-index refuses there once the index is gone.
func TestFixturePublicationLeavesSeedReceiptForInitialization(t *testing.T) {
	fake, store := newPublicationStore(t)
	engine := publicationEngine()
	entry := publicationEntry(1, 1, fake.now())
	engineStore := writeSealedFixture(t, entry, "seed database")
	consumer := codegraphbases.Consumer{Objects: *store, Buckets: codegraphbases.BucketPair{
		"us-west1": publicationWest, "us-central1": publicationCentral,
	}}
	receipt := publicationEnginePrefix + engine.Hash + "/seed-receipts/" + entry.Generation + ".json"
	want := map[string]any{
		"repo": publicationRepo, "repositoryId": float64(publicationRepositoryID), "engine": engine.Hash, "generation": entry.Generation,
	}
	publish := func(step string) {
		t.Helper()
		publication, err := consumer.PublishFixture(t.Context(), publicationRepo, engineStore, entry.Generation, &engine)
		if err != nil {
			t.Fatalf("%s: PublishFixture = %+v, %v", step, publication, err)
		}
		for _, bucket := range []string{publicationWest, publicationCentral} {
			stored, ok := fake.object(bucket, receipt)
			var got map[string]any
			if !ok || json.Unmarshal(stored.body, &got) != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("%s: %s holds seed receipt %t with %s, want %v", step, bucket, ok, stored.body, want)
			}
		}
	}
	publish("first publication")
	fake.remove(publicationWest, receipt)
	publish("publication into buckets that already list the generation")

	fake.remove(publicationWest, publicationIndex(engine))
	backend := jobStorage{store: store, request: Request{
		Repo: publicationRepo, RepositoryID: publicationRepositoryID, Engine: engine,
	}, stderr: io.Discard}
	err := backend.operations(jobspec.InitializeIndex, "", "", "").maintain(t.Context(), publicationWest)
	if _, indexed := fake.object(publicationWest, publicationIndex(engine)); err == nil || indexed || !strings.Contains(err.Error(), "gs://"+publicationWest+"/"+receipt) {
		t.Fatalf("initialize-index after the seeded index was lost: indexed=%t error=%v, want a refusal naming the receipt", indexed, err)
	}
	// Control: the bucket that kept its index initializes without writing it.
	kept, _ := fake.object(publicationCentral, publicationIndex(engine))
	if err := backend.operations(jobspec.InitializeIndex, "", "", "").maintain(t.Context(), publicationCentral); err != nil {
		t.Fatalf("initialize-index beside a kept index: %v", err)
	}
	if after, ok := fake.object(publicationCentral, publicationIndex(engine)); !ok || after.generation != kept.generation {
		t.Fatalf("initialize-index rewrote the kept index: generation %d to %d", kept.generation, after.generation)
	}
}

// Spec v32 line 404: a sequence allocated beside an existing index stays above every sequence the chain
// published in either bucket, including the durable runSequence of a retired entry.
func TestFixturePublicationSequencesAboveRetiredEntries(t *testing.T) {
	fake, store := newPublicationStore(t)
	engine := publicationEngine()
	const retiredSequence = 41
	fake.putJSON(publicationWest, publicationIndex(engine), codegraphbases.Index{
		Engine: engine, Entries: []codegraphbases.Entry{}, Withdrawn: []string{},
		Retired: []codegraphbases.RetiredEntry{{Generation: publicationGeneration(9), RunSequence: retiredSequence, LeftAt: fake.now()}},
	}, fake.now())
	entry := publicationEntry(1, 1, fake.now())
	consumer := codegraphbases.Consumer{Objects: *store, Buckets: codegraphbases.BucketPair{
		"us-west1": publicationWest, "us-central1": publicationCentral,
	}}
	if _, err := consumer.PublishFixture(t.Context(), publicationRepo, writeSealedFixture(t, entry, "database"), entry.Generation, &engine); err != nil {
		t.Fatal(err)
	}
	for _, bucket := range []string{publicationWest, publicationCentral} {
		index := readPublicationIndex(t, store, bucket, engine)
		if len(index.Entries) != 1 || index.Entries[0].Generation != entry.Generation || index.Entries[0].RunSequence <= retiredSequence {
			t.Fatalf("%s lists %+v, want %s at a sequence above the retired sequence %d", bucket, index.Entries, entry.Generation, retiredSequence)
		}
	}
}

func TestWithdrawJobRefusesMissingIndex(t *testing.T) {
	engine := publicationEngine()
	withdrawn := publicationGeneration(3)
	for _, initialized := range []bool{false, true} {
		t.Run(fmt.Sprintf("initialized=%t", initialized), func(t *testing.T) {
			fake, store := newPublicationStore(t)
			if initialized {
				if err := store.InitializeIndex(t.Context(), publicationWest, publicationRepo, publicationRepositoryID, engine); err != nil {
					t.Fatal(err)
				}
			}
			backend := jobStorage{store: store, request: Request{
				Repo: publicationRepo, RepositoryID: publicationRepositoryID, Engine: engine, WithdrawGeneration: withdrawn,
			}, stderr: io.Discard}
			err := backend.operations(jobspec.Withdraw, "", "", "").maintain(t.Context(), publicationWest)
			if !initialized {
				if _, indexed := fake.object(publicationWest, publicationIndex(engine)); !errors.Is(err, storage.ErrObjectNotExist) || indexed {
					t.Fatalf("withdraw Job without an index: indexed=%t error=%v, want object-not-exist and no index", indexed, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if index := readPublicationIndex(t, store, publicationWest, engine); !reflect.DeepEqual(index.Withdrawn, []string{withdrawn}) {
				t.Fatalf("withdrawn generations = %v, want [%s]", index.Withdrawn, withdrawn)
			}
		})
	}
}

// Spec v32 line 516: a withdrawal that finds no index object creates none. `publish --test --withdraw`
// finds the generation in one bucket and must report the other bucket, which has no index, as that
// bucket's failure without writing an index there.
func TestFixtureWithdrawalRefusesBucketWithoutIndex(t *testing.T) {
	fake, store := newPublicationStore(t)
	engine := publicationEngine()
	sources := codegraphbases.Sources{Revision: 1, Sources: []codegraphbases.Source{
		{RepositoryID: publicationRepositoryID, Repo: publicationRepo, DefaultBranch: "main"},
	}}
	for _, bucket := range []string{publicationWest, publicationCentral} {
		fake.putJSON(bucket, codegraphbases.SourcesObjectName, sources, fake.now())
	}
	entry := publishFixture(t, store, publicationWest, publicationEntry(1, 1, fake.now()), "database")
	consumer := codegraphbases.Consumer{Objects: *store, Buckets: codegraphbases.BucketPair{
		"us-west1": publicationWest, "us-central1": publicationCentral,
	}}
	err := consumer.WithdrawFixture(t.Context(), publicationRepo, engine.Hash, entry.Generation)
	if _, indexed := fake.object(publicationCentral, publicationIndex(engine)); indexed {
		t.Fatalf("withdrawal created an index in %s, which had none (error %v)", publicationCentral, err)
	}
	if !errors.Is(err, storage.ErrObjectNotExist) || !strings.Contains(err.Error(), publicationCentral+":") || strings.Contains(err.Error(), publicationWest+":") {
		t.Fatalf("withdrawal returned %v, want object-not-exist for %s alone", err, publicationCentral)
	}
	// Control: the bucket that holds the index records the withdrawal.
	index := readPublicationIndex(t, store, publicationWest, engine)
	if !reflect.DeepEqual(index.Withdrawn, []string{entry.Generation}) || len(index.Entries) != 1 || !index.Entries[0].Withdrawn {
		t.Fatalf("%s index after withdrawal = %+v, want %s withdrawn", publicationWest, index, entry.Generation)
	}
}

func TestStoredIndexReadRefusesMisCasedEntries(t *testing.T) {
	t.Parallel()
	fake, store := newPublicationStore(t)
	engine := publicationEngine()
	entry := publishFixture(t, store, publicationWest, publicationEntry(1, 1, fake.now()), "fixture database")
	name := publicationIndex(engine)
	canonical, ok := fake.object(publicationWest, name)
	if !ok {
		t.Fatal("canonical index was not stored")
	}
	read := func() (codegraphbases.Index, int64, error) {
		return store.ReadIndex(t.Context(), publicationWest, publicationRepo, publicationRepositoryID, engine.Hash)
	}
	index, generation, err := read()
	if err != nil || generation != canonical.generation || len(index.Entries) != 1 || index.Entries[0].Generation != entry.Generation {
		t.Fatalf("canonical stored index = %+v at generation %d, error %v", index, generation, err)
	}
	fake.put(publicationWest, name, withMisCasedStoredField(t, canonical.body, "entries", "Entries"), canonical.created)
	index, generation, err = read()
	if err == nil || errors.Is(err, storage.ErrObjectNotExist) {
		t.Fatalf("mis-cased Entries returned index %+v at generation %d, error %v; want a wire refusal", index, generation, err)
	}
}

func TestListPublicationRefusesMisCasedStoredRevision(t *testing.T) {
	t.Parallel()
	fake, store := newPublicationStore(t)
	const name = codegraphbases.SourcesObjectName
	canonicalList := codegraphbases.Sources{Revision: 3, Sources: []codegraphbases.Source{}}
	if changed, err := store.PublishSources(t.Context(), publicationWest, canonicalList); !changed || err != nil {
		t.Fatalf("seed canonical source list = (%v, %v)", changed, err)
	}
	canonical, ok := fake.object(publicationWest, name)
	if !ok {
		t.Fatal("canonical source list was not stored")
	}
	b := jobStorage{store: store, request: Request{
		Sources: codegraphbases.Sources{Revision: 2, Sources: []codegraphbases.Source{}},
	}}
	publish := b.operations(jobspec.List, "", "", "").writeSources
	if err := publish(t.Context(), publicationWest); err != nil {
		t.Fatalf("publishing an older revision over a canonical list: %v", err)
	}
	if unchanged, ok := fake.object(publicationWest, name); !ok || unchanged.generation != canonical.generation {
		t.Fatal("the older revision replaced the canonical source list")
	}
	bad := fake.put(publicationWest, name, withMisCasedStoredField(t, canonical.body, "revision", "Revision"), canonical.created)
	fake.beforeWrite(publicationWest, name, func() {
		t.Error("the builder attempted to overwrite the malformed source list")
	})
	if err := publish(t.Context(), publicationWest); err == nil || errors.Is(err, storage.ErrObjectNotExist) {
		t.Errorf("publishing over a mis-cased stored Revision = %v, want a wire refusal", err)
	}
	if unchanged, ok := fake.object(publicationWest, name); !ok || unchanged.generation != bad.generation || !bytes.Equal(unchanged.body, bad.body) {
		t.Fatal("the malformed list object changed after the attempted publication")
	}
}

func withMisCasedStoredField(t *testing.T, canonical []byte, key, misCasedKey string) []byte {
	t.Helper()
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(canonical, &fields); err != nil {
		t.Fatal(err)
	}
	value, ok := fields[key]
	if _, duplicate := fields[misCasedKey]; !ok || duplicate {
		t.Fatalf("expected %q and no %q in canonical payload %s", key, misCasedKey, canonical)
	}
	delete(fields, key)
	fields[misCasedKey] = value
	body, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	return body
}
