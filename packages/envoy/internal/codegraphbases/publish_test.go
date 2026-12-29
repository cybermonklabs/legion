package codegraphbases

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
	"slices"
	"strconv"
	"testing"
	"time"

	"cloud.google.com/go/storage"
	"github.com/santhosh-tekuri/jsonschema/v6"
	"google.golang.org/api/googleapi"
)

func objectTestSealed(t *testing.T) (string, Entry) {
	t.Helper()
	dir := t.TempDir()
	for name, data := range map[string][]byte{
		"manifest.json": readObjectGolden(t, "manifest"),
		"codegraph.db":  []byte("database from the local builder"),
	} {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0400); err != nil {
			t.Fatal(err)
		}
	}
	return dir, Entry{
		Generation: objectTestGeneration, Commit: objectTestCommit, Tree: objectTestTree, Kind: "full",
		Created: time.Date(2027, 1, 5, 10, 0, 0, 0, time.UTC), Run: "cgb-full-example", RunSequence: 5,
	}
}

func objectTestEngine() Engine {
	return Engine{Hash: objectTestEngineHash, Release: "v1.0.0", Settings: map[string]string{}}
}

func TestPublishAndDownloadPreserveEngineOwnedResolutionInputs(t *testing.T) {
	want := readObjectGolden(t, "manifest")
	var manifest map[string]any
	if err := json.Unmarshal(want, &manifest); err != nil {
		t.Fatal(err)
	}
	inputs, ok := manifest["resolutionInputs"].([]any)
	if !ok || len(inputs) != 2 {
		t.Fatal("fixture must contain one legacy and one v4 resolver input")
	}
	legacy, _ := inputs[0].(map[string]any)
	v4, _ := inputs[1].(map[string]any)
	if legacy["kind"] != "exists" || v4["op"] == nil || v4["digest"] == nil {
		t.Fatal("fixture must exercise both resolver input formats")
	}

	schemaBytes, err := os.ReadFile(filepath.Join("testdata", "manifest.schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	var document any
	if err := json.Unmarshal(schemaBytes, &document); err != nil {
		t.Fatal(err)
	}
	const location = "https://example.test/manifest.schema.json"
	compiler := jsonschema.NewCompiler()
	if err := compiler.AddResource(location, document); err != nil {
		t.Fatal(err)
	}
	schema, err := compiler.Compile(location)
	if err != nil {
		t.Fatal(err)
	}
	if err := schema.Validate(manifest); err != nil {
		t.Fatalf("manifest schema rejected the resolver inputs: %v", err)
	}
	manifest["resolutionInputs"] = []any{"not an object"}
	if err := schema.Validate(manifest); err == nil {
		t.Fatal("manifest schema accepted a non-object resolver input")
	}
	manifest["resolutionInputs"] = []any{map[string]any{}}
	if err := schema.Validate(manifest); err != nil {
		t.Fatalf("manifest schema imposed fields on an engine-owned resolver input: %v", err)
	}

	_, store := newObjectTestStore(t)
	sealed, entry := objectTestSealed(t)
	engine := objectTestEngine()
	result, published, err := store.PublishGeneration(t.Context(), objectTestBucket, objectTestRepo, engine, entry, sealed)
	if err != nil || result != "ok" {
		t.Fatalf("PublishGeneration = %q, %v", result, err)
	}
	staging := t.TempDir()
	if _, err := store.Download(t.Context(), objectTestBucket, objectTestRepo, engine.Hash, published, staging); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(staging, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("published and downloaded manifest changed bytes:\n got %q\nwant %q", got, want)
	}
}

func TestPublishGenerationRereadsAfterIndexPreconditionAndKeepsWithdrawal(t *testing.T) {
	fake, store := newObjectTestStore(t)
	sealed, entry := objectTestSealed(t)
	engine := objectTestEngine()
	indexName := objectTestIndexName()
	var raceGeneration int64
	concurrent, err := json.Marshal(Index{
		Engine: engine, Withdrawn: []string{entry.Generation},
		Retired: []RetiredEntry{{Generation: objectTestOtherGeneration, LeftAt: entry.Created}},
	})
	if err != nil {
		t.Fatal(err)
	}
	fake.beforeUpload = func(name string) {
		if name == indexName && raceGeneration == 0 {
			raceGeneration = fake.putLocked(name, concurrent)
		}
	}
	result, written, err := store.PublishGeneration(t.Context(), objectTestBucket, objectTestRepo, engine, entry, sealed)
	if err != nil || result != "ok" || !written.Withdrawn || written.Raw != objectTestDigest([]byte("database from the local builder")) {
		t.Fatalf("PublishGeneration = %q %+v %v", result, written, err)
	}
	want := []storageTestRequest{
		{"media", indexName, ""},
		{"upload", objectTestGenerationPrefix(entry.Generation) + "manifest.json", "0"},
		{"upload", objectTestGenerationPrefix(entry.Generation) + "codegraph.db.zst", "0"},
		{"upload", indexName, "0"},
		{"media", indexName, ""},
		{"upload", indexName, strconv.FormatInt(raceGeneration, 10)},
	}
	if got := fake.history(); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("Cloud Storage requests = %v, want %v", got, want)
	}
	index, _, err := store.ReadIndex(t.Context(), objectTestBucket, objectTestRepo, engine.Hash)
	if err != nil || len(index.Entries) != 1 || !EntryWithdrawn(index, index.Entries[0]) || len(index.Retired) != 1 || index.Retired[0].Generation != objectTestOtherGeneration {
		t.Fatalf("published index = %+v, %v", index, err)
	}
	if _, err := store.Download(t.Context(), objectTestBucket, objectTestRepo, engine.Hash, written, t.TempDir()); err != nil {
		t.Fatalf("download published bytes: %v", err)
	}
}

func TestPublishGenerationDoesNotIndexFailedImmutableUploads(t *testing.T) {
	for _, scenario := range []string{"create collision", "bad return CRC32C", "second upload refused"} {
		t.Run(scenario, func(t *testing.T) {
			fake, store := newObjectTestStore(t)
			sealed, entry := objectTestSealed(t)
			manifestName := objectTestGenerationPrefix(entry.Generation) + "manifest.json"
			databaseName := objectTestGenerationPrefix(entry.Generation) + "codegraph.db.zst"
			switch scenario {
			case "create collision":
				fake.put(manifestName, []byte("earlier writer"))
			case "bad return CRC32C":
				fake.badCRC = databaseName
			case "second upload refused":
				fake.failUpload = databaseName
			}
			result, _, err := store.PublishGeneration(t.Context(), objectTestBucket, objectTestRepo, objectTestEngine(), entry, sealed)
			if err == nil || result != "upload" {
				t.Fatalf("PublishGeneration = %q %v", result, err)
			}
			for _, req := range fake.history() {
				if req.kind == "upload" && req.name == objectTestIndexName() {
					t.Fatal("failed immutable upload attempted to expose a partial generation")
				}
			}
			_, _, err = store.ReadIndex(t.Context(), objectTestBucket, objectTestRepo, objectTestEngineHash)
			if !errors.Is(err, storage.ErrObjectNotExist) {
				t.Fatalf("failed immutable upload changed the index: %v", err)
			}
		})
	}
}

func TestPublishGenerationUsesNewestUsableTargetAndNeverMovesSequenceBackward(t *testing.T) {
	for _, scenario := range []string{"same target", "newer sequence same target", "older sequence", "older sequence same target", "withdrawn target", "missing target object"} {
		t.Run(scenario, func(t *testing.T) {
			fake, store := newObjectTestStore(t)
			sealed, entry := objectTestSealed(t)
			loaded := seedObjectTestGeneration(t, fake).entry
			loaded.Generation = objectTestOtherGeneration
			loaded.RunSequence = 4
			loaded.Created = entry.Created.Add(-time.Minute)
			loaded.Run = "cgb-full-earlier"
			loaded.Kind = "full"
			moveObject := func(ref ObjectRef, leaf string) ObjectRef {
				data := fake.objects[ref.Object][ref.ObjectGeneration]
				fake.mu.Lock()
				delete(fake.live, ref.Object)
				delete(fake.objects, ref.Object)
				fake.mu.Unlock()
				ref.Object = objectTestGenerationPrefix(loaded.Generation) + leaf
				ref.ObjectGeneration = fake.put(ref.Object, data)
				return ref
			}
			loaded.Manifest = moveObject(loaded.Manifest, "manifest.json")
			loaded.Database = moveObject(loaded.Database, "codegraph.db.zst")
			want := "ok"
			index := Index{Engine: objectTestEngine(), Entries: []Entry{loaded}}
			switch scenario {
			case "same target":
				want = "skipped"
				entry.RunSequence = loaded.RunSequence
			case "newer sequence same target":
				want = "skipped"
			case "older sequence":
				want = "superseded"
				entry.Commit = objectTestTree
				entry.RunSequence = loaded.RunSequence - 1
			case "older sequence same target":
				want = "superseded"
				entry.RunSequence = loaded.RunSequence - 1
			case "withdrawn target":
				index.Withdrawn = []string{loaded.Generation}
			case "missing target object":
				index.Entries[0].Database.ObjectGeneration = 999
			}
			fake.putJSON(objectTestIndexName(), index)
			result, _, err := store.PublishGeneration(t.Context(), objectTestBucket, objectTestRepo, objectTestEngine(), entry, sealed)
			if err != nil || result != want {
				t.Fatalf("PublishGeneration = %q %v, want %q", result, err, want)
			}
			if want != "ok" {
				for _, req := range fake.history() {
					if req.kind == "upload" {
						t.Fatalf("publication outcome %q attempted an upload: %+v", want, req)
					}
				}
			}
		})
	}
}

func TestPublishSourcesChecksRevisionAgainAfterPrecondition(t *testing.T) {
	fake, store := newObjectTestStore(t)
	const name = "v1/sources.json"
	changed, err := store.PublishSources(t.Context(), objectTestBucket, Sources{Revision: 2, Sources: []Source{{Repo: objectTestRepo, DefaultBranch: "main"}}})
	if err != nil || !changed {
		t.Fatalf("initial publication = %v, %v", changed, err)
	}
	fake.mu.Lock()
	firstGeneration := fake.live[name]
	fake.beforeUpload = func(name string) {
		fake.putLocked(name, []byte(`{"revision":4,"sources":[{"repo":"github.com/example/widget","defaultBranch":"work/new"}]}`))
	}
	fake.mu.Unlock()
	changed, err = store.PublishSources(t.Context(), objectTestBucket, Sources{Revision: 3})
	if err != nil || changed {
		t.Fatalf("delayed publication = %v, %v", changed, err)
	}
	changed, err = store.PublishSources(t.Context(), objectTestBucket, Sources{Revision: 4})
	if err != nil || changed {
		t.Fatalf("same revision publication = %v, %v", changed, err)
	}
	result, _, err := store.ReadSources(t.Context(), objectTestBucket)
	if err != nil || result.Revision != 4 || len(result.Sources) != 1 || result.Sources[0].DefaultBranch != "work/new" {
		t.Fatalf("ReadSources = %+v, %v", result, err)
	}
	var uploads []storageTestRequest
	for _, request := range fake.history() {
		if request.kind == "upload" {
			uploads = append(uploads, request)
		}
	}
	want := []storageTestRequest{{"upload", name, "0"}, {"upload", name, strconv.FormatInt(firstGeneration, 10)}}
	if fmt.Sprint(uploads) != fmt.Sprint(want) {
		t.Fatalf("uploads = %v, want %v", uploads, want)
	}
}

func TestWriteRunResultKeepsReplacingPodOutcomeAndHistory(t *testing.T) {
	preempted := RunResult{
		Job: "cgb-replaced", Attempt: 1, Cluster: "first-worker",
		Pods: []string{objectTestGeneration}, Outcome: "preempted", Reason: "node drained",
	}
	replacement := RunResult{
		Job: preempted.Job, Attempt: preempted.Attempt, Cluster: "second-worker",
		KubernetesServiceAccount: "builds/example-builder", GoogleAccount: "builder@example.invalid",
		Pods:    []string{objectTestOtherGeneration},
		Buckets: map[string]BucketResult{"region-west": {Result: "ok", Entry: objectTestOtherGeneration}},
		Phases:  []RunPhase{}, Bytes: 42,
	}
	want := replacement
	want.Pods = []string{objectTestGeneration, objectTestOtherGeneration}

	t.Run("replacement and repeated receipt", func(t *testing.T) {
		_, store := newObjectTestStore(t)
		for _, result := range []RunResult{preempted, replacement, replacement} {
			if err := store.WriteRunResult(t.Context(), objectTestBucket, objectTestRepo, objectTestEngineHash, result); err != nil {
				t.Fatal(err)
			}
		}
		got, err := store.ReadRunResult(t.Context(), objectTestBucket, objectTestRepo, objectTestEngineHash, replacement.Job)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("durable replacement receipt = %+v, %v, want %+v", got, err, want)
		}
	})

	t.Run("late preemption loses create precondition", func(t *testing.T) {
		fake, store := newObjectTestStore(t)
		name, err := RunResultObjectName(objectTestRepo, objectTestEngineHash, replacement.Job)
		if err != nil {
			t.Fatal(err)
		}
		body, err := json.Marshal(replacement)
		if err != nil {
			t.Fatal(err)
		}
		var raceGeneration int64
		fake.mu.Lock()
		fake.beforeUpload = func(object string) {
			if object == name && raceGeneration == 0 {
				raceGeneration = fake.putLocked(name, body)
			}
		}
		fake.mu.Unlock()
		if err := store.WriteRunResult(t.Context(), objectTestBucket, objectTestRepo, objectTestEngineHash, preempted); err != nil {
			t.Fatal(err)
		}
		got, err := store.ReadRunResult(t.Context(), objectTestBucket, objectTestRepo, objectTestEngineHash, replacement.Job)
		slices.Sort(got.Pods)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("durable receipt after late preemption = %+v, %v, want %+v", got, err, want)
		}
		requests := fake.history()
		wantRequests := []storageTestRequest{
			{"media", name, ""},
			{"upload", name, "0"},
			{"media", name, ""},
			{"upload", name, strconv.FormatInt(raceGeneration, 10)},
			{"media", name, ""},
		}
		if !slices.Equal(requests, wantRequests) {
			t.Fatalf("Cloud Storage requests = %v, want %v", requests, wantRequests)
		}
	})
}

func TestWithdrawRecordsAbsentGenerationAndPreservesConcurrentEntries(t *testing.T) {
	fake, store := newObjectTestStore(t)
	engine := objectTestEngine()
	_, entry := objectTestSealed(t)
	entry.Generation = objectTestOtherGeneration
	indexName := objectTestIndexName()
	concurrent, err := json.Marshal(Index{Engine: engine, Entries: []Entry{entry}, Withdrawn: []string{entry.Generation}})
	if err != nil {
		t.Fatal(err)
	}
	var concurrentlyWritten bool
	fake.beforeUpload = func(name string) {
		if !concurrentlyWritten {
			fake.putLocked(name, concurrent)
			concurrentlyWritten = true
		}
	}
	if err := store.Withdraw(t.Context(), objectTestBucket, objectTestRepo, engine, objectTestGeneration); err != nil {
		t.Fatal(err)
	}
	if err := store.Withdraw(t.Context(), objectTestBucket, objectTestRepo, engine, objectTestOtherGeneration); err != nil {
		t.Fatal(err)
	}
	index, _, err := store.ReadIndex(t.Context(), objectTestBucket, objectTestRepo, objectTestEngineHash)
	if err != nil || len(index.Entries) != 1 || !index.Entries[0].Withdrawn || len(index.Withdrawn) != 2 || index.Withdrawn[0] != objectTestOtherGeneration || index.Withdrawn[1] != objectTestGeneration {
		t.Fatalf("%s = %+v, %v", indexName, index, err)
	}
}

func TestWithdrawStopsAfterFivePreconditionRetries(t *testing.T) {
	fake, store := newObjectTestStore(t)
	engine := objectTestEngine()
	body, err := json.Marshal(Index{Engine: engine})
	if err != nil {
		t.Fatal(err)
	}
	fake.beforeUpload = func(name string) { fake.putLocked(name, body) }
	err = store.Withdraw(t.Context(), objectTestBucket, objectTestRepo, engine, objectTestGeneration)
	var apiErr *googleapi.Error
	if !errors.As(err, &apiErr) || apiErr.Code != 412 {
		t.Fatalf("Withdraw = %v, want 412", err)
	}
	reads, uploads := 0, 0
	for _, request := range fake.history() {
		switch request.kind {
		case "media":
			reads++
		case "upload":
			uploads++
		}
	}
	if reads != 6 || uploads != 6 {
		t.Fatalf("reads = %d, uploads = %d, want initial attempt plus five retries", reads, uploads)
	}
}

func TestPublishPreparedGenerationRunsHookBeforeAppendOnlyOnce(t *testing.T) {
	fake, store := newObjectTestStore(t)
	sealed, entry := objectTestSealed(t)
	prepared, err := PrepareGeneration(t.Context(), sealed)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = prepared.Close() })
	calls := 0
	hook := func(context.Context) error {
		calls++
		want := []storageTestRequest{
			{"media", objectTestIndexName(), ""},
			{"upload", objectTestGenerationPrefix(entry.Generation) + "manifest.json", "0"},
			{"upload", objectTestGenerationPrefix(entry.Generation) + "codegraph.db.zst", "0"},
		}
		if got := fake.history(); fmt.Sprint(got) != fmt.Sprint(want) {
			t.Errorf("hook ran after requests %v, want %v", got, want)
		}
		return store.Withdraw(t.Context(), objectTestBucket, objectTestRepo, objectTestEngine(), objectTestOtherGeneration)
	}
	result, _, err := store.PublishPreparedGeneration(t.Context(), objectTestBucket, objectTestRepo, objectTestEngine(), entry, prepared, hook)
	if err != nil || result != "ok" || calls != 1 {
		t.Fatalf("PublishPreparedGeneration = %q %v, hook calls = %d", result, err, calls)
	}
	result, _, err = store.PublishPreparedGeneration(t.Context(), objectTestBucket, objectTestRepo, objectTestEngine(), entry, prepared, hook)
	if err != nil || result != "skipped" || calls != 1 {
		t.Fatalf("PublishPreparedGeneration replay = %q %v, hook calls = %d", result, err, calls)
	}
}

func TestPrepareGenerationRejectsPartialCompressorInput(t *testing.T) {
	sealed, _ := objectTestSealed(t)
	compress := func(_ context.Context, raw io.Reader, compressed io.Writer) error {
		_, err := io.CopyN(compressed, raw, 1)
		return err
	}
	prepared, err := PrepareGenerationWithCompressor(t.Context(), sealed, compress)
	if err == nil {
		_ = prepared.Close()
		t.Fatal("compressor returned only one byte of the sealed database and preparation succeeded")
	}
}
