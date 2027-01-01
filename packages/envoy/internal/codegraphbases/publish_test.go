package codegraphbases

import (
	"bytes"
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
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
		RepositoryID: objectTestRepositoryID,
		Generation:   objectTestGeneration, Commit: objectTestCommit, Tree: objectTestTree, Kind: "full",
		Created: time.Date(2027, 1, 5, 10, 0, 0, 0, time.UTC), Run: "cgb-full-example", RunSequence: 5,
	}
}

func objectTestEngine() Engine {
	return Engine{Hash: objectTestEngineHash, Release: "v1.0.0", Settings: map[string]string{}}
}

func seedEmptyObjectTestIndex(fake *objectTestServer) int64 {
	return fake.putJSON(objectTestIndexName(), Index{
		Engine: objectTestEngine(), Entries: []Entry{}, Withdrawn: []string{}, Retired: []RetiredEntry{},
	})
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

	fake, store := newObjectTestStore(t)
	seedEmptyObjectTestIndex(fake)
	sealed, entry := objectTestSealed(t)
	engine := objectTestEngine()
	result, published, err := store.PublishGeneration(t.Context(), objectTestBucket, objectTestRepo, engine, entry, sealed)
	if err != nil || result != "ok" {
		t.Fatalf("PublishGeneration = %q, %v", result, err)
	}
	staging := t.TempDir()
	if _, err := store.Download(t.Context(), objectTestBucket, objectTestRepo, objectTestRepositoryID, engine.Hash, published, staging); err != nil {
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
	initialGeneration := seedEmptyObjectTestIndex(fake)
	var raceGeneration int64
	concurrent, err := jsonv2.Marshal(Index{
		Engine: engine, Withdrawn: []string{entry.Generation},
		Retired: []RetiredEntry{{Generation: objectTestOtherGeneration, RunSequence: 1, LeftAt: entry.Created}},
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
		{"upload", indexName, strconv.FormatInt(initialGeneration, 10)},
		{"media", indexName, ""},
		{"upload", indexName, strconv.FormatInt(raceGeneration, 10)},
	}
	if got := fake.history(); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("Cloud Storage requests = %v, want %v", got, want)
	}
	index, _, err := store.ReadIndex(t.Context(), objectTestBucket, objectTestRepo, objectTestRepositoryID, engine.Hash)
	if err != nil || len(index.Entries) != 1 || !EntryWithdrawn(index, index.Entries[0]) || len(index.Retired) != 1 || index.Retired[0].Generation != objectTestOtherGeneration {
		t.Fatalf("published index = %+v, %v", index, err)
	}
	if _, err := store.Download(t.Context(), objectTestBucket, objectTestRepo, objectTestRepositoryID, engine.Hash, written, t.TempDir()); err != nil {
		t.Fatalf("download published bytes: %v", err)
	}
}

func TestPublishGenerationDoesNotIndexFailedImmutableUploads(t *testing.T) {
	for _, scenario := range []string{"create collision", "bad return CRC32C", "second upload refused"} {
		t.Run(scenario, func(t *testing.T) {
			fake, store := newObjectTestStore(t)
			original := seedEmptyObjectTestIndex(fake)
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
			index, version, err := store.ReadIndex(t.Context(), objectTestBucket, objectTestRepo, objectTestRepositoryID, objectTestEngineHash)
			if err != nil || version != original || len(index.Entries) != 0 {
				t.Fatalf("failed immutable upload changed the index: generation=%d index=%+v error=%v", version, index, err)
			}
		})
	}
}

func TestPublishGenerationUsesNewestUsableTargetAndNeverMovesSequenceBackward(t *testing.T) {
	for _, scenario := range []string{
		"same target", "newer sequence same target", "older sequence", "older sequence same target",
		"withdrawn target", "missing target object", "higher withdrawn entry", "higher entry missing its database",
		"equal entry missing its database",
	} {
		t.Run(scenario, func(t *testing.T) {
			fake, store := newObjectTestStore(t)
			sealed, entry := objectTestSealed(t)
			loaded := seedObjectTestGeneration(t, fake).entry
			loaded.Generation = objectTestOtherGeneration
			loaded.RunSequence = 4
			loaded.Created = entry.Created.Add(-time.Minute)
			loaded.PublishedAt = loaded.Created.Add(time.Second)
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
				want = "skipped"
				entry.RunSequence = loaded.RunSequence - 1
			case "withdrawn target", "higher withdrawn entry":
				index.Withdrawn = []string{loaded.Generation}
				if scenario == "higher withdrawn entry" {
					want = "upload"
					entry.RunSequence = loaded.RunSequence - 1
				}
			case "missing target object", "higher entry missing its database", "equal entry missing its database":
				index.Entries[0].Database.ObjectGeneration = 999
				switch scenario {
				case "higher entry missing its database":
					want = "upload"
					entry.RunSequence = loaded.RunSequence - 1
				case "equal entry missing its database":
					want = "upload"
					entry.RunSequence = loaded.RunSequence
				}
			}
			fake.putJSON(objectTestIndexName(), index)
			result, written, err := store.PublishGeneration(t.Context(), objectTestBucket, objectTestRepo, objectTestEngine(), entry, sealed)
			if result != want || (err != nil) != (want == "upload") {
				t.Fatalf("PublishGeneration = %q %v, want %q (error=%t)", result, err, want, want == "upload")
			}
			if want != "ok" && written.Generation != "" {
				t.Fatalf("unpublished outcome returned generation %q", written.Generation)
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

func TestPublishGenerationDistinguishesCorruptFromMissingNewerDatabase(t *testing.T) {
	for _, scenario := range []struct {
		name       string
		missing    bool
		wantResult string
		wantErr    error
	}{
		{name: "exact database version missing", missing: true, wantResult: "skipped"},
		{name: "exact database size mismatch", wantResult: "upload", wantErr: ErrObjectIntegrity},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			fake, store := newObjectTestStore(t)
			seedEmptyObjectTestIndex(fake)
			ctx := t.Context()
			engine := objectTestEngine()
			sealed, incoming := objectTestSealed(t)
			incoming.RunSequence = 3
			store.Now = func() time.Time { return incoming.Created }

			publishPrior := func(generation, commit string, sequence int64) Entry {
				t.Helper()
				prior := incoming
				prior.Generation, prior.Commit, prior.RunSequence = generation, commit, sequence
				prior.Run = fmt.Sprintf("cgb-full-prior-%d", sequence)
				manifest := readObjectGolden(t, "manifest")
				manifest = bytes.Replace(manifest, []byte(incoming.Generation), []byte(prior.Generation), 1)
				manifest = bytes.Replace(manifest, []byte(incoming.Commit), []byte(prior.Commit), 1)
				dir := t.TempDir()
				if err := os.WriteFile(filepath.Join(dir, "manifest.json"), manifest, 0400); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "codegraph.db"), []byte("prior database"), 0400); err != nil {
					t.Fatal(err)
				}
				result, published, err := store.PublishGeneration(ctx, objectTestBucket, objectTestRepo, engine, prior, dir)
				if err != nil || result != "ok" {
					t.Fatalf("seed run sequence %d: PublishGeneration = %q, %v", sequence, result, err)
				}
				return published
			}

			older := publishPrior(objectTestOtherGeneration, incoming.Commit, 1)
			newer := publishPrior("00000000-0000-4000-8000-000000000003", objectTestTree, 2)
			database := newer.Database
			fake.mu.Lock()
			versions := fake.objects[database.Object]
			if scenario.missing {
				delete(versions, database.ObjectGeneration)
				delete(fake.live, database.Object)
			} else {
				versions[database.ObjectGeneration] = append(versions[database.ObjectGeneration], 0)
			}
			fake.mu.Unlock()

			start := len(fake.history())
			result, written, err := store.PublishGeneration(ctx, objectTestBucket, objectTestRepo, engine, incoming, sealed)
			if result != scenario.wantResult || !errors.Is(err, scenario.wantErr) || written.Generation != "" {
				t.Errorf("PublishGeneration = %q, generation %q, error %v; want %q, no generation, error %v", result, written.Generation, err, scenario.wantResult, scenario.wantErr)
			}

			requests := fake.history()[start:]
			metadataRequest := func(ref ObjectRef) storageTestRequest {
				return storageTestRequest{"attrs", ref.Object, strconv.FormatInt(ref.ObjectGeneration, 10)}
			}
			if !slices.Contains(requests, metadataRequest(database)) {
				t.Errorf("publication did not read metadata for the newer database version: %v", requests)
			}
			if scenario.missing && !slices.Contains(requests, metadataRequest(older.Database)) {
				t.Errorf("publication did not check the older database after the HTTP 404: %v", requests)
			}
			for _, request := range requests {
				if request.kind == "upload" {
					t.Errorf("publication attempted to write %q: %+v", request.name, request)
				}
			}
		})
	}
}

func TestPublishSourcesChecksRevisionAgainAfterPrecondition(t *testing.T) {
	fake, store := newObjectTestStore(t)
	const name = "v1/sources.json"
	changed, err := store.PublishSources(t.Context(), objectTestBucket, Sources{Revision: 2, Sources: []Source{{Repo: objectTestRepo, RepositoryID: objectTestRepositoryID, DefaultBranch: "main"}}})
	if err != nil || !changed {
		t.Fatalf("initial publication = %v, %v", changed, err)
	}
	fake.mu.Lock()
	firstGeneration := fake.live[name]
	fake.beforeUpload = func(name string) {
		fake.putLocked(name, []byte(`{"revision":4,"sources":[{"repo":"github.com/example/widget","repositoryId":123456789,"defaultBranch":"work/new"}]}`))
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

func TestPublishSourcesKeepsInitializedRevisionOnReadLoss(t *testing.T) {
	for _, name := range []string{"true_initial_absence", "readable_newer_winner", "newer_winner_disappears", "readable_eligible_winner"} {
		t.Run(name, func(t *testing.T) {
			fake, store := newObjectTestStore(t)
			var statuses []int
			fake.handleRequest = func(w http.ResponseWriter, req *http.Request) bool {
				response := httptest.NewRecorder()
				fake.mu.Lock()
				fake.serveLocked(response, req)
				statuses = append(statuses, response.Code)
				fake.mu.Unlock()
				for header, values := range response.Header() {
					w.Header()[header] = values
				}
				w.WriteHeader(response.Code)
				_, _ = response.Body.WriteTo(w)
				return true
			}
			object := SourcesObjectName
			read := storageTestRequest{kind: "media", name: object}
			create := storageTestRequest{kind: "upload", name: object, generation: "0"}
			winner := []byte(`{"revision":5,"sources":[]}`)
			if name == "readable_eligible_winner" {
				winner = []byte(`{"revision":3,"sources":[{"repo":"github.com/example/widget","repositoryId":123456789,"defaultBranch":"main"}]}`)
			}
			var first, last int64
			var wantRequests []storageTestRequest
			var wantStatuses []int
			if name == "true_initial_absence" {
				wantRequests = []storageTestRequest{read, create}
				wantStatuses = []int{http.StatusNotFound, http.StatusOK}
			} else {
				first = fake.put(object, []byte(`{"revision":3,"sources":[]}`))
				fake.beforeUpload = func(key string) {
					if key != object || fake.live[key] != first {
						return
					}
					last = fake.putLocked(key, winner)
					if name == "newer_winner_disappears" {
						delete(fake.live, key)
					}
				}
				wantRequests = []storageTestRequest{read, {kind: "upload", name: object, generation: strconv.FormatInt(first, 10)}, read}
				wantStatuses = []int{http.StatusOK, http.StatusPreconditionFailed, http.StatusOK}
				if name == "newer_winner_disappears" {
					wantStatuses[2] = http.StatusNotFound
				}
			}

			changed, err := store.PublishSources(t.Context(), objectTestBucket, Sources{Revision: 4})
			fake.mu.Lock()
			requests, actualStatuses := slices.Clone(fake.requests), slices.Clone(statuses)
			live := fake.live[object]
			liveBody, winnerBody := string(fake.objects[object][live]), string(fake.objects[object][last])
			fake.mu.Unlock()
			if len(requests) < len(wantRequests) || len(actualStatuses) < len(wantStatuses) ||
				!slices.Equal(requests[:len(wantRequests)], wantRequests) || !slices.Equal(actualStatuses[:len(wantStatuses)], wantStatuses) {
				t.Fatalf("fixture did not reach the expected source-list observation and write sequence: %v, statuses %v", requests, actualStatuses)
			}
			if name == "readable_eligible_winner" {
				if last <= first || winnerBody != string(winner) {
					t.Fatalf("fixture did not retain the readable winner: old=%d newer=%d bytes=%q", first, last, winnerBody)
				}
				wantRequests = append(wantRequests, storageTestRequest{kind: "upload", name: object, generation: strconv.FormatInt(last, 10)})
				wantStatuses = append(wantStatuses, http.StatusOK)
				if !slices.Equal(requests, wantRequests) || !slices.Equal(actualStatuses, wantStatuses) ||
					!changed || err != nil || live <= last || liveBody != `{"revision":4,"sources":[]}` {
					t.Fatalf("PublishSources did not retry against the readable winner: changed=%t err=%v live=%d body=%q requests=%v statuses=%v",
						changed, err, live, liveBody, requests, actualStatuses)
				}
				return
			}
			if name == "newer_winner_disappears" {
				if last <= first || winnerBody != string(winner) {
					t.Fatalf("fixture did not retain the newer published revision at its immutable version: old=%d newer=%d bytes=%q", first, last, winnerBody)
				}
				if live != 0 {
					if len(requests) != 4 || len(actualStatuses) != 4 || requests[3] != create || actualStatuses[3] != http.StatusOK {
						t.Fatalf("fixture saw an unexpected live version after supplier loss: live=%d requests=%v statuses=%v", live, requests, actualStatuses)
					}
					t.Errorf("PublishSources recreated an older list after the winning revision was unavailable: live=%d body=%q statuses=%v", live, liveBody, actualStatuses)
				}
				if !slices.Equal(requests, wantRequests) || !slices.Equal(actualStatuses, wantStatuses) {
					t.Errorf("PublishSources continued past the unavailable list read: %v, statuses=%v", requests, actualStatuses)
				}
				if changed || err == nil || errors.Is(err, storage.ErrObjectNotExist) {
					t.Errorf("PublishSources returned changed=%t, err=%v after losing an initialized list, want uncertainty", changed, err)
				}
				return
			}
			if !slices.Equal(requests, wantRequests) || !slices.Equal(actualStatuses, wantStatuses) || err != nil {
				t.Fatalf("source-list control wrote unexpectedly: %v, statuses=%v, err=%v", requests, actualStatuses, err)
			}
			if name == "true_initial_absence" {
				if !changed || live == 0 || liveBody != `{"revision":4,"sources":[]}` {
					t.Errorf("first-open absence did not authorize revision four creation: changed=%t live=%d body=%q", changed, live, liveBody)
				}
			} else if changed || live != last || liveBody != string(winner) {
				t.Errorf("delayed publication did not preserve the readable revision five winner: changed=%t live=%d body=%q", changed, live, liveBody)
			}
		})
	}
}

func TestWithdrawRecordsAbsentGenerationAndPreservesConcurrentEntries(t *testing.T) {
	fake, store := newObjectTestStore(t)
	engine := objectTestEngine()
	concurrentEngine := objectTestEngine()
	concurrentEngine.Release = "v1.0.1"
	concurrentEngine.Settings["CODEGRAPH_PARSE_TIMEOUT_MS"] = "2000"
	var fixture Index
	if err := jsonv2.Unmarshal(readObjectGolden(t, "index"), &fixture); err != nil {
		t.Fatal(err)
	}
	entry := fixture.Entries[1]
	indexName := objectTestIndexName()
	concurrent, err := jsonv2.Marshal(Index{Engine: concurrentEngine, Entries: []Entry{entry}, Withdrawn: []string{entry.Generation}})
	if err != nil {
		t.Fatal(err)
	}
	seedEmptyObjectTestIndex(fake)
	var concurrentlyWritten bool
	fake.beforeUpload = func(name string) {
		if !concurrentlyWritten {
			fake.putLocked(name, concurrent)
			concurrentlyWritten = true
		}
	}
	if err := store.WithdrawFromExistingIndex(t.Context(), objectTestBucket, objectTestRepo, objectTestRepositoryID, engine, objectTestGeneration); err != nil {
		t.Fatal(err)
	}
	if err := store.WithdrawFromExistingIndex(t.Context(), objectTestBucket, objectTestRepo, objectTestRepositoryID, engine, objectTestOtherGeneration); err != nil {
		t.Fatal(err)
	}
	index, _, err := store.ReadIndex(t.Context(), objectTestBucket, objectTestRepo, objectTestRepositoryID, objectTestEngineHash)
	if err != nil || len(index.Entries) != 1 || !index.Entries[0].Withdrawn || len(index.Withdrawn) != 2 || index.Withdrawn[0] != objectTestOtherGeneration || index.Withdrawn[1] != objectTestGeneration {
		t.Fatalf("%s = %+v, %v", indexName, index, err)
	}
	if got := index.Entries[0]; got.Generation != entry.Generation || got.Manifest != entry.Manifest || got.Database != entry.Database {
		t.Fatalf("withdrawal replaced the concurrently published generation or object references: %+v", got)
	}
	if index.Engine.Release != concurrentEngine.Release || index.Engine.Settings["CODEGRAPH_PARSE_TIMEOUT_MS"] != "2000" {
		t.Fatalf("withdrawal replaced the concurrently published engine row: %+v", index.Engine)
	}
}

// Spec v32 line 516: a withdrawal that finds no index object creates none, also when the index
// disappears between a precondition failure and the reread. A first read that finds no index returns
// storage.ErrObjectNotExist. An index that the first read found and the reread after HTTP 412 does not
// find is lost after initialization: that outcome is UNKNOWN (ruling 104), not a plain absence. A
// readable winner still gets the withdrawal.
func TestWithdrawFromExistingIndexCreatesNoIndex(t *testing.T) {
	for _, tc := range []struct {
		name        string
		retryStatus int
	}{
		{name: "first_open_404"},
		{name: "initialized_winner", retryStatus: http.StatusOK},
		{name: "initialized_reread_404", retryStatus: http.StatusNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake, store := newObjectTestStore(t)
			engine, indexName := objectTestEngine(), objectTestIndexName()
			var statuses []int
			fake.handleRequest = func(w http.ResponseWriter, r *http.Request) bool {
				response := httptest.NewRecorder()
				fake.mu.Lock()
				fake.serveLocked(response, r)
				statuses = append(statuses, response.Code)
				fake.mu.Unlock()
				for name, values := range response.Header() {
					w.Header()[name] = values
				}
				w.WriteHeader(response.Code)
				_, _ = response.Body.WriteTo(w)
				return true
			}

			var initialized []byte
			var firstGeneration, winnerGeneration int64
			if tc.retryStatus != 0 {
				initialized = readObjectGolden(t, "index")
				if tc.retryStatus == http.StatusNotFound {
					firstGeneration = fake.put(indexName, initialized)
				} else {
					firstGeneration = fake.putJSON(indexName, Index{Engine: engine})
				}
				fake.beforeUpload = func(name string) {
					if name != indexName || fake.live[name] != firstGeneration {
						return
					}
					if tc.retryStatus == http.StatusNotFound {
						delete(fake.live, name)
					} else {
						winnerGeneration = fake.putLocked(name, initialized)
					}
				}
			}

			err := store.WithdrawFromExistingIndex(t.Context(), objectTestBucket, objectTestRepo, objectTestRepositoryID, engine, objectTestOtherGeneration)
			fake.mu.Lock()
			gotRequests, gotStatuses := slices.Clone(fake.requests), slices.Clone(statuses)
			liveGeneration := fake.live[indexName]
			originalBody := fake.objects[indexName][firstGeneration]
			fake.mu.Unlock()

			read := storageTestRequest{"media", indexName, ""}
			wantRequests := []storageTestRequest{read}
			wantStatuses := []int{http.StatusNotFound}
			if tc.retryStatus != 0 {
				wantRequests = []storageTestRequest{read, {"upload", indexName, strconv.FormatInt(firstGeneration, 10)}, read}
				wantStatuses = []int{http.StatusOK, http.StatusPreconditionFailed, tc.retryStatus}
				if tc.retryStatus == http.StatusOK {
					wantRequests = append(wantRequests, storageTestRequest{"upload", indexName, strconv.FormatInt(winnerGeneration, 10)})
					wantStatuses = append(wantStatuses, http.StatusOK)
				}
			}
			if len(gotRequests) < len(wantRequests) || len(gotStatuses) < len(wantStatuses) ||
				!slices.Equal(gotRequests[:len(wantRequests)], wantRequests) || !slices.Equal(gotStatuses[:len(wantStatuses)], wantStatuses) {
				t.Fatalf("WithdrawFromExistingIndex sent %v with HTTP statuses %v, want it to reach %v with %v", gotRequests, gotStatuses, wantRequests, wantStatuses)
			}
			if len(gotRequests) != len(wantRequests) || len(gotStatuses) != len(wantStatuses) {
				t.Errorf("WithdrawFromExistingIndex continued past the expected index requests: %v with HTTP statuses %v", gotRequests, gotStatuses)
			}

			if tc.retryStatus != http.StatusOK {
				if liveGeneration != 0 {
					t.Errorf("WithdrawFromExistingIndex created index generation %d where the read found none", liveGeneration)
				}
				if tc.retryStatus == http.StatusNotFound && !bytes.Equal(originalBody, initialized) {
					t.Error("WithdrawFromExistingIndex changed the original version containing withdrawal and retirement records")
				}
				if tc.retryStatus == http.StatusNotFound {
					if !errors.Is(err, ErrObjectIntegrity) || errors.Is(err, storage.ErrObjectNotExist) || storePreconditionFailed(err) {
						t.Errorf("WithdrawFromExistingIndex returned %v after the retry read returned HTTP 404, want ErrObjectIntegrity for the initialized index, not a plain absence or HTTP 412", err)
					}
				} else if !errors.Is(err, storage.ErrObjectNotExist) {
					t.Errorf("WithdrawFromExistingIndex returned %v for a missing index, want storage.ErrObjectNotExist", err)
				}
				return
			}

			if err != nil {
				t.Fatalf("WithdrawFromExistingIndex: %v", err)
			}
			index, generation, err := store.ReadIndex(t.Context(), objectTestBucket, objectTestRepo, objectTestRepositoryID, engine.Hash)
			if err != nil || generation != liveGeneration || generation <= winnerGeneration {
				t.Fatalf("ReadIndex returned generation %d, %v, want live generation %d after generation %d", generation, err, liveGeneration, winnerGeneration)
			}

			retired := RetiredEntry{
				Generation:  "00000000-0000-4000-8000-000000000003",
				RunSequence: 1,
				LeftAt:      time.Date(2027, 1, 5, 10, 0, 0, 0, time.UTC),
			}
			if !slices.Equal(index.Withdrawn, []string{objectTestGeneration, objectTestOtherGeneration}) ||
				!slices.Equal(index.Retired, []RetiredEntry{retired}) ||
				len(index.Entries) != 2 || index.Entries[0].Generation != objectTestGeneration || !index.Entries[0].Withdrawn ||
				index.Entries[1].Generation != objectTestOtherGeneration || !index.Entries[1].Withdrawn {
				t.Fatalf("index after retry = %+v, want the winner's entries, prior withdrawal and retirement plus the requested withdrawal", index)
			}
		})
	}
}

func TestWithdrawStopsAfterFivePreconditionRetries(t *testing.T) {
	fake, store := newObjectTestStore(t)
	engine := objectTestEngine()
	body, err := jsonv2.Marshal(Index{Engine: engine})
	if err != nil {
		t.Fatal(err)
	}
	fake.put(objectTestIndexName(), body)
	fake.beforeUpload = func(name string) { fake.putLocked(name, body) }
	err = store.WithdrawFromExistingIndex(t.Context(), objectTestBucket, objectTestRepo, objectTestRepositoryID, engine, objectTestGeneration)
	var apiErr *googleapi.Error
	if !errors.As(err, &apiErr) || apiErr.Code != 412 {
		t.Fatalf("WithdrawFromExistingIndex = %v, want 412", err)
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

func TestPublishPreparedGenerationRefusesMissingIndex(t *testing.T) {
	for _, name := range []string{"before_upload", "during_index_update"} {
		t.Run(name, func(t *testing.T) {
			fake, store := newObjectTestStore(t)
			var seeded int64
			if name == "during_index_update" {
				seeded = seedEmptyObjectTestIndex(fake)
				fake.beforeUpload = func(object string) {
					if object == objectTestIndexName() {
						delete(fake.live, object)
					}
				}
			}
			sealed, entry := objectTestSealed(t)
			prepared, err := PrepareGeneration(t.Context(), sealed)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = prepared.Close() })
			result, _, err := store.PublishPreparedGeneration(t.Context(), objectTestBucket, objectTestRepo, objectTestEngine(), entry, prepared, nil)
			if name == "during_index_update" {
				if result != "upload" || !errors.Is(err, ErrObjectIntegrity) || errors.Is(err, storage.ErrObjectNotExist) || storePreconditionFailed(err) {
					t.Fatalf("ordinary publication returned %q, %v after the index it read vanished before its conditional write, want ErrObjectIntegrity for the initialized index, not a plain absence or HTTP 412", result, err)
				}
				history := fake.history()
				write := slices.Index(history, storageTestRequest{"upload", objectTestIndexName(), strconv.FormatInt(seeded, 10)})
				if write < 0 || !slices.Contains(history[write+1:], storageTestRequest{"media", objectTestIndexName(), ""}) {
					t.Fatalf("ordinary publication sent %v, want its conditional index write at generation %d and a retry read after it", history, seeded)
				}
			} else if result != "upload" || !errors.Is(err, storage.ErrObjectNotExist) {
				t.Fatalf("ordinary publication accepted a missing index: %q, %v", result, err)
			}
			for _, req := range fake.history() {
				if req.kind == "upload" && (name == "before_upload" || req.name == objectTestIndexName() && req.generation == "0") {
					t.Fatalf("ordinary publication attempted to recreate a missing index: %+v", req)
				}
			}
		})
	}
}

func TestPublishPreparedGenerationRunsHookBeforeAppendOnlyOnce(t *testing.T) {
	fake, store := newObjectTestStore(t)
	seedEmptyObjectTestIndex(fake)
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
		return store.WithdrawFromExistingIndex(t.Context(), objectTestBucket, objectTestRepo, objectTestRepositoryID, objectTestEngine(), objectTestOtherGeneration)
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

// InitializeIndex writes an index only where none exists, with a create-only write. When another
// writer creates the index between the first read and that write, InitializeIndex refuses with the
// HTTP 412, writes nothing more and keeps that index, and a rerun accepts the index it finds.
func TestInitializeIndexCreatesOnlyAnAbsentIndex(t *testing.T) {
	indexName := objectTestIndexName()
	engine := objectTestEngine()
	kept, err := jsonv2.Marshal(Index{Engine: engine, Entries: []Entry{}, Withdrawn: []string{objectTestGeneration}, Retired: []RetiredEntry{}})
	if err != nil {
		t.Fatal(err)
	}
	create := storageTestRequest{"upload", indexName, "0"}
	type observation struct {
		requests, uploads []storageTestRequest
		versions          int
		live              []byte
	}
	observe := func(fake *objectTestServer, start int) observation {
		o := observation{requests: fake.history()[start:]}
		for _, request := range o.requests {
			if request.kind == "upload" {
				o.uploads = append(o.uploads, request)
			}
		}
		fake.mu.Lock()
		o.versions = len(fake.objects[indexName])
		o.live = fake.objects[indexName][fake.live[indexName]]
		fake.mu.Unlock()
		return o
	}
	for _, tc := range []struct {
		name     string
		existing bool
		winner   bool
	}{
		{name: "absent"},
		{name: "existing", existing: true},
		{name: "concurrent_creator", winner: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake, store := newObjectTestStore(t)
			serveFixtureObjectList(fake)
			if tc.existing {
				fake.put(indexName, kept)
			}
			if tc.winner {
				fake.beforeUpload = func(name string) {
					if name == indexName && fake.live[name] == 0 {
						fake.putLocked(name, kept)
					}
				}
			}
			err := store.InitializeIndex(t.Context(), objectTestBucket, objectTestRepo, objectTestRepositoryID, engine)
			got := observe(fake, 0)
			switch {
			case tc.existing:
				if err != nil || len(got.uploads) != 0 || got.versions != 1 || !bytes.Equal(got.live, kept) {
					t.Fatalf("InitializeIndex beside an existing index = %v, writes %v, %d versions, live %s; want success, no write and that index alone", err, got.uploads, got.versions, got.live)
				}
			case tc.winner:
				checkIndexCreateLost(t, err, objectTestBucket, indexName)
				if !slices.Equal(got.uploads, []storageTestRequest{create}) || got.requests[len(got.requests)-1] != create {
					t.Errorf("InitializeIndex sent %v, want one create-only write of %s and no request after it", got.requests, indexName)
				}
				if got.versions != 1 || !bytes.Equal(got.live, kept) {
					t.Errorf("%d versions of the index after the lost create, live %s, want only the other writer's %s", got.versions, got.live, kept)
				}
				if t.Failed() {
					return
				}
				fake.mu.Lock()
				fake.beforeUpload = nil
				fake.mu.Unlock()
				start := len(fake.history())
				err := store.InitializeIndex(t.Context(), objectTestBucket, objectTestRepo, objectTestRepositoryID, engine)
				rerun := observe(fake, start)
				if err != nil || len(rerun.uploads) != 0 || rerun.versions != 1 || !bytes.Equal(rerun.live, kept) {
					t.Fatalf("InitializeIndex rerun after the lost create = %v, writes %v, %d versions, live %s; want success, no write and the other writer's index alone", err, rerun.uploads, rerun.versions, rerun.live)
				}
			default:
				if err != nil || !slices.Equal(got.uploads, []storageTestRequest{create}) {
					t.Fatalf("InitializeIndex of an absent index = %v, writes %v; want success after one create-only write of %s", err, got.uploads, indexName)
				}
				index, err := store.ReadIndexForEngine(t.Context(), objectTestBucket, objectTestRepo, objectTestRepositoryID, engine)
				if err != nil || len(index.Entries) != 0 || len(index.Withdrawn) != 0 || len(index.Retired) != 0 {
					t.Fatalf("created index = %+v, %v, want an empty index of the engine", index, err)
				}
			}
		})
	}
}

// Ruling 208: two first seeders of one chain race. The first reads no index, and the second runs
// whole before the first's create-only write lands. Exactly one index exists afterwards: the
// second's. The first refuses with the HTTP 412 and sends nothing more.
func TestInitializeIndexTwoFirstSeedersLeaveOneIndex(t *testing.T) {
	fake, store := newObjectTestStore(t)
	serveFixtureObjectList(fake)
	indexName := objectTestIndexName()
	engine := objectTestEngine()
	list := fake.handleRequest
	var held atomic.Bool
	second := make(chan error, 1)
	fake.handleRequest = func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method == http.MethodPost && held.CompareAndSwap(false, true) {
			second <- store.InitializeIndex(t.Context(), objectTestBucket, objectTestRepo, objectTestRepositoryID, engine)
		}
		return list(w, r)
	}
	firstErr := store.InitializeIndex(t.Context(), objectTestBucket, objectTestRepo, objectTestRepositoryID, engine)
	var secondErr error
	select {
	case secondErr = <-second:
	default:
		t.Fatalf("the first seeder sent no create, so the second seeder never ran; first seeder: %v", firstErr)
	}
	if secondErr != nil {
		t.Errorf("second seeder, whose create landed first: %v", secondErr)
	}
	checkIndexCreateLost(t, firstErr, objectTestBucket, indexName)
	create := storageTestRequest{"upload", indexName, "0"}
	history := fake.history()
	var uploads []storageTestRequest
	for _, request := range history {
		if request.kind == "upload" {
			uploads = append(uploads, request)
		}
	}
	if !slices.Equal(uploads, []storageTestRequest{create, create}) || history[len(history)-1] != create {
		t.Errorf("seeders sent %v, want two create-only writes of %s and nothing after the losing one", history, indexName)
	}
	fake.mu.Lock()
	versions := len(fake.objects[indexName])
	fake.mu.Unlock()
	if versions != 1 {
		t.Errorf("%d versions of %s after the race, want exactly one", versions, indexName)
	}
	index, err := store.ReadIndexForEngine(t.Context(), objectTestBucket, objectTestRepo, objectTestRepositoryID, engine)
	if err != nil || len(index.Entries) != 0 || len(index.Withdrawn) != 0 || len(index.Retired) != 0 {
		t.Errorf("index after the race = %+v, %v, want the empty index of the engine", index, err)
	}
}

func checkIndexCreateLost(t *testing.T, err error, bucket, object string, advice ...string) {
	t.Helper()
	if err == nil {
		t.Errorf("lost create of gs://%s/%s returned no error", bucket, object)
		return
	}
	if !errors.Is(err, ErrIndexCreateLost) {
		t.Errorf("lost create of gs://%s/%s = %v, want ErrIndexCreateLost", bucket, object, err)
	}
	var lost *googleapi.Error
	if !errors.As(err, &lost) || lost.Code != http.StatusPreconditionFailed {
		t.Errorf("lost create of gs://%s/%s = %v, want it to wrap the HTTP %d", bucket, object, err, http.StatusPreconditionFailed)
		return
	}
	text := err.Error()
	for _, leak := range []string{"googleapi", lost.Message, strconv.Itoa(lost.Code)} {
		if leak != "" && strings.Contains(text, leak) {
			t.Errorf("lost create text %q holds %q from the storage error", text, leak)
		}
	}
	for _, want := range append([]string{"gs://" + bucket + "/" + object, "another writer"}, advice...) {
		if !strings.Contains(text, want) {
			t.Errorf("lost create text %q does not hold %q", text, want)
		}
	}
}

// Ruling 104: an index that is missing after a fixture seeded the chain is lost history, and
// InitializeIndex must not hide it under a new empty index.
func TestInitializeIndexRefusesMissingIndexWithSeedReceipt(t *testing.T) {
	fake, store := newObjectTestStore(t)
	serveFixtureObjectList(fake)
	engine := objectTestEngine()
	if err := store.writeSeedReceipt(t.Context(), objectTestBucket, objectTestRepo, objectTestRepositoryID, engine.Hash, objectTestGeneration); err != nil {
		t.Fatal(err)
	}
	receipts, err := store.ReadSeedReceipts(t.Context(), objectTestBucket, objectTestRepo, objectTestRepositoryID, engine.Hash)
	if err != nil || len(receipts) != 1 {
		t.Fatalf("ReadSeedReceipts after the receipt write = %v, %v, want one receipt", receipts, err)
	}
	start := len(fake.history())
	err = store.InitializeIndex(t.Context(), objectTestBucket, objectTestRepo, objectTestRepositoryID, engine)
	for receipt := range receipts {
		if err == nil || !strings.Contains(err.Error(), "UNKNOWN") || !strings.Contains(err.Error(), receipt) {
			t.Fatalf("InitializeIndex = %v, want UNKNOWN naming %s", err, receipt)
		}
	}
	for _, request := range fake.history()[start:] {
		if request.kind == "upload" {
			t.Fatalf("InitializeIndex wrote %s while a seed receipt exists", request.name)
		}
	}
}

// A failed seed receipt listing is no evidence that a bucket without an index holds no seed receipt
// (ruling 104). InitializeIndex refuses that bucket with the listing error, writes nothing there and
// leaves the index missing.
func TestInitializeIndexRefusesUnlistableSeedReceipts(t *testing.T) {
	const denial = "seed receipt listing denied"
	fake, store := newObjectTestStore(t)
	listingPath := "/storage/v1/b/" + objectTestBucket + "/o"
	listings := 0
	fake.handleRequest = func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != http.MethodGet || r.URL.Path != listingPath {
			return false
		}
		fake.mu.Lock()
		listings++
		fake.mu.Unlock()
		storageTestHTTPError(w, http.StatusForbidden, denial)
		return true
	}
	err := store.InitializeIndex(t.Context(), objectTestBucket, objectTestRepo, objectTestRepositoryID, objectTestEngine())
	fake.mu.Lock()
	denied := listings
	fake.mu.Unlock()
	if denied == 0 {
		t.Fatalf("InitializeIndex never listed the seed receipts, so the listing failure was never injected: %v", err)
	}
	var apiErr *googleapi.Error
	if !errors.As(err, &apiErr) || apiErr.Code != http.StatusForbidden || !strings.Contains(err.Error(), denial) || !strings.Contains(err.Error(), objectTestBucket) {
		t.Errorf("InitializeIndex whose seed receipts could not be listed = %v; want a refusal of %s that wraps the HTTP %d listing error %q", err, objectTestBucket, http.StatusForbidden, denial)
	}
	for _, request := range fake.history() {
		if request.kind == "upload" {
			t.Errorf("InitializeIndex wrote %s although the seed receipts could not be listed", request.name)
		}
	}
	if _, _, readErr := store.ReadIndex(t.Context(), objectTestBucket, objectTestRepo, objectTestRepositoryID, objectTestEngineHash); !errors.Is(readErr, storage.ErrObjectNotExist) {
		t.Errorf("index after the refused initialization: %v, want it missing", readErr)
	}
}

// InitializeIndex accepts an existing index only for the registered engine row.
func TestInitializeIndexRefusesAnotherEngineRow(t *testing.T) {
	fake, store := newObjectTestStore(t)
	serveFixtureObjectList(fake)
	stored := objectTestEngine()
	stored.Release = "v0.9.0"
	fake.putJSON(objectTestIndexName(), Index{Engine: stored, Entries: []Entry{}, Withdrawn: []string{}, Retired: []RetiredEntry{}})
	start := len(fake.history())
	err := store.InitializeIndex(t.Context(), objectTestBucket, objectTestRepo, objectTestRepositoryID, objectTestEngine())
	if !errors.Is(err, ErrObjectIntegrity) {
		t.Fatalf("InitializeIndex over an index of release %s = %v, want an integrity error", stored.Release, err)
	}
	for _, request := range fake.history()[start:] {
		if request.kind == "upload" {
			t.Fatalf("InitializeIndex wrote %s over an index of another engine row", request.name)
		}
	}
}

func TestReadIndexForEngineRequiresTheRegisteredEngineRow(t *testing.T) {
	stored := Engine{Hash: objectTestEngineHash, Release: "v1.0.0", Settings: map[string]string{ParseTimeoutSetting: "1000"}}
	for _, tc := range []struct {
		name       string
		registered Engine
		bodyHash   string
		missing    bool
	}{
		{name: "registered", registered: stored},
		{name: "other_release", registered: Engine{Hash: stored.Hash, Release: "v1.0.1", Settings: map[string]string{ParseTimeoutSetting: "1000"}}},
		{name: "other_setting_value", registered: Engine{Hash: stored.Hash, Release: stored.Release, Settings: map[string]string{ParseTimeoutSetting: "2000"}}},
		{name: "extra_setting", registered: Engine{Hash: stored.Hash, Release: stored.Release, Settings: map[string]string{ParseTimeoutSetting: "1000", ValueReferencesSetting: "1"}}},
		{name: "other_hash_in_body", registered: stored, bodyHash: strings.Repeat("d", 64)},
		{name: "missing_index", registered: stored, missing: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake, store := newObjectTestStore(t)
			if !tc.missing {
				body := stored
				if tc.bodyHash != "" {
					body.Hash = tc.bodyHash
				}
				fake.putJSON(objectTestIndexName(), Index{Engine: body, Entries: []Entry{}, Withdrawn: []string{}, Retired: []RetiredEntry{}})
			}
			index, err := store.ReadIndexForEngine(t.Context(), objectTestBucket, objectTestRepo, objectTestRepositoryID, tc.registered)
			switch {
			case tc.missing:
				if !errors.Is(err, storage.ErrObjectNotExist) {
					t.Fatalf("ReadIndexForEngine of a missing index = %v, want storage.ErrObjectNotExist", err)
				}
			case tc.name == "registered":
				if err != nil || index.Engine.Release != stored.Release || index.Engine.Settings[ParseTimeoutSetting] != "1000" {
					t.Fatalf("ReadIndexForEngine = %+v, %v, want the stored engine row", index.Engine, err)
				}
			default:
				if !errors.Is(err, ErrObjectIntegrity) {
					t.Fatalf("ReadIndexForEngine with registered %+v over stored %+v (hash %q) = %v, want an integrity error",
						tc.registered, stored, tc.bodyHash, err)
				}
			}
		})
	}
}

// ReadSeedReceipts names each receipt that a fixture wrote, and refuses a receipt under the chain's
// prefix whose body names another chain or generation.
func TestReadSeedReceiptsChecksEachReceiptIdentity(t *testing.T) {
	own := seedReceipt{Repo: objectTestRepo, RepositoryID: objectTestRepositoryID, Engine: objectTestEngineHash, Generation: objectTestGeneration}
	for _, tc := range []struct {
		name    string
		receipt seedReceipt
	}{
		{name: "written"},
		{name: "other_engine", receipt: seedReceipt{Repo: own.Repo, RepositoryID: own.RepositoryID, Engine: strings.Repeat("d", 64), Generation: own.Generation}},
		{name: "other_repository_id", receipt: seedReceipt{Repo: own.Repo, RepositoryID: own.RepositoryID + 1, Engine: own.Engine, Generation: own.Generation}},
		{name: "other_generation", receipt: seedReceipt{Repo: own.Repo, RepositoryID: own.RepositoryID, Engine: own.Engine, Generation: objectTestOtherGeneration}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake, store := newObjectTestStore(t)
			serveFixtureObjectList(fake)
			if err := store.writeSeedReceipt(t.Context(), objectTestBucket, own.Repo, own.RepositoryID, own.Engine, own.Generation); err != nil {
				t.Fatal(err)
			}
			var written []string
			for _, request := range fake.history() {
				if request.kind == "upload" {
					written = append(written, request.name)
				}
			}
			if len(written) != 1 {
				t.Fatalf("writeSeedReceipt uploaded %v, want one receipt", written)
			}
			if tc.name != "written" {
				fake.putJSON(written[0], tc.receipt)
			}
			receipts, err := store.ReadSeedReceipts(t.Context(), objectTestBucket, own.Repo, own.RepositoryID, own.Engine)
			if tc.name == "written" {
				want := map[string]string{"gs://" + objectTestBucket + "/" + written[0]: own.Generation}
				if err != nil || !maps.Equal(receipts, want) {
					t.Fatalf("ReadSeedReceipts = %v, %v, want %v", receipts, err, want)
				}
				return
			}
			if !errors.Is(err, ErrObjectIntegrity) {
				t.Fatalf("ReadSeedReceipts with receipt %+v under generation %s = %v, %v, want an integrity error", tc.receipt, own.Generation, receipts, err)
			}
		})
	}
}
