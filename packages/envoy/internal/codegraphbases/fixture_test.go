package codegraphbases

import (
	"bytes"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

const fixtureTestRegion = "example"

func TestPublishFixturePreservesEngineRowAndManifest(t *testing.T) {
	const engineJSON = `{"cli":"1.6.7","extraction":30,"schema":17,"search":1,"resolutionInputs":2,"overlay":1,"ambiguousNameCeiling":42,"settings":{"CODEGRAPH_PARSE_TIMEOUT_MS":15000,"CODEGRAPH_VALUE_REFS":false}}`
	wantEngine := Engine{
		Hash:    "5df456ed748345b2e3e8cb8e002e95fcdbd627ed56eb2ce87175cc02a84904a8",
		Release: "v1.6.7",
		Settings: map[string]string{
			"CODEGRAPH_AMBIGUOUS_NAME_CEILING": "  +42tail",
			"CODEGRAPH_PARSE_TIMEOUT_MS":       "15000",
			"CODEGRAPH_VALUE_REFS":             "0",
		},
	}
	var manifest map[string]json.RawMessage
	if err := json.Unmarshal(readObjectGolden(t, "manifest"), &manifest); err != nil {
		t.Fatal(err)
	}
	manifest["engine"] = json.RawMessage(engineJSON)
	manifest["resolutionInputs"] = json.RawMessage(`[]`)
	manifestBytes, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	manifestBytes = append(manifestBytes, '\n')

	for _, test := range []struct {
		name, repo string
		row        *Engine
	}{
		{name: "explicit repo", repo: objectTestRepo},
		{name: "manifest discovery"},
		{name: "existing index supplies metadata", row: &Engine{Hash: wantEngine.Hash, Release: "v1.6.7-fork.2", Settings: map[string]string{}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			fake, store := newObjectTestStore(t)
			indexName := "v1/" + objectTestRepo + "/repositories/123456789/engines/" + wantEngine.Hash + "/index.json"
			fake.putJSON(indexName, Index{Engine: wantEngine, Retired: []RetiredEntry{
				{Generation: objectTestOtherGeneration, RunSequence: 42, LeftAt: time.Unix(100, 0).UTC()},
			}})
			consumer := Consumer{Objects: store, Buckets: BucketPair{fixtureTestRegion: objectTestBucket}}
			engineStore := t.TempDir()
			sealed := filepath.Join(engineStore, objectTestRepo, "bases", objectTestGeneration)
			lifecycleWrite(t, filepath.Join(sealed, "manifest.json"), string(manifestBytes))
			lifecycleWrite(t, filepath.Join(sealed, "codegraph.db"), "sealed database fixture data")

			result, err := consumer.PublishFixture(t.Context(), test.repo, engineStore, objectTestGeneration, test.row)
			if err != nil {
				t.Fatalf("PublishFixture: %v", err)
			}
			if result.Repo != objectTestRepo || result.Engine != wantEngine.Hash || result.Generation != objectTestGeneration ||
				!maps.Equal(result.Buckets, map[string]string{fixtureTestRegion: "ok"}) {
				t.Fatalf("PublishFixture = %+v", result)
			}

			index, indexVersion, err := store.ReadIndex(t.Context(), objectTestBucket, objectTestRepo, objectTestRepositoryID, wantEngine.Hash)
			if err != nil {
				t.Fatal(err)
			}
			if index.Engine.Release != wantEngine.Release || !maps.Equal(index.Engine.Settings, wantEngine.Settings) {
				t.Errorf("published index engine = %+v, want %+v", index.Engine, wantEngine)
			}
			if len(index.Entries) != 1 || index.Entries[0].Generation != objectTestGeneration || index.Entries[0].RepositoryID != objectTestRepositoryID {
				t.Fatalf("published index entries = %+v, want one entry for %s", index.Entries, objectTestGeneration)
			}
			if index.Entries[0].RunSequence != 43 {
				t.Fatalf("seed sequence = %d, want 43 above retired sequence 42", index.Entries[0].RunSequence)
			}
			receiptName := strings.TrimSuffix(indexName, "index.json") + "seed-receipts/" + objectTestGeneration + ".json"
			receipt, generation, err := readStoreJSON[struct {
				Generation string `json:"generation"`
			}](t.Context(), store, objectTestBucket, receiptName)
			if err != nil || generation <= 0 || receipt.Generation != objectTestGeneration {
				t.Fatalf("successful fixture publication has no seed receipt for %s: result=%+v version=%d err=%v", objectTestGeneration, receipt, generation, err)
			}
			retry, err := consumer.PublishFixture(t.Context(), test.repo, engineStore, objectTestGeneration, test.row)
			if err != nil || retry.Buckets[fixtureTestRegion] != "skipped" {
				t.Fatalf("repeated fixture publication = %+v, %v; want skipped", retry, err)
			}
			fake.mu.Lock()
			indexAfterRetry, receiptAfterRetry := fake.live[indexName], fake.live[receiptName]
			fake.mu.Unlock()
			if indexAfterRetry != indexVersion || receiptAfterRetry != generation {
				t.Fatal("repeated fixture publication replaced its index or receipt")
			}

			serveFixtureObjectList(fake)
			receiptURI := "gs://" + objectTestBucket + "/" + receiptName
			receipts, err := store.ReadSeedReceipts(t.Context(), objectTestBucket, objectTestRepo, objectTestRepositoryID, wantEngine.Hash)
			if err != nil || !maps.Equal(receipts, map[string]string{receiptURI: objectTestGeneration}) {
				t.Fatalf("seed receipt inventory = %+v, %v; want %s", receipts, err, receiptURI)
			}
			fake.mu.Lock()
			fake.mediaGeneration[receiptName] = generation + 1
			fake.mu.Unlock()
			receipts, err = store.ReadSeedReceipts(t.Context(), objectTestBucket, objectTestRepo, objectTestRepositoryID, wantEngine.Hash)
			if !errors.Is(err, ErrObjectIntegrity) || receipts != nil {
				t.Fatalf("wrong receipt version yielded inventory %+v, %v", receipts, err)
			}
			staging := t.TempDir()
			if _, err := store.Download(t.Context(), objectTestBucket, objectTestRepo, objectTestRepositoryID, wantEngine.Hash, index.Entries[0], staging); err != nil {
				t.Fatalf("download published generation: %v", err)
			}
			got, err := os.ReadFile(filepath.Join(staging, "manifest.json"))
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, manifestBytes) {
				t.Fatalf("published manifest bytes = %q, want %q", got, manifestBytes)
			}
		})
	}
}

func TestWithdrawFixtureMarksRequestedGeneration(t *testing.T) {
	for _, test := range []struct{ name, repo, engine string }{
		{name: "explicit chain", repo: objectTestRepo, engine: objectTestEngineHash},
		{name: "explicit repo discovers engine", repo: objectTestRepo},
		{name: "bucket discovery"},
	} {
		t.Run(test.name, func(t *testing.T) {
			fake, store := newObjectTestStore(t)
			serveFixtureObjectList(fake)
			if test.repo != "" {
				fake.putJSON(SourcesObjectName, Sources{Revision: 1, Sources: []Source{
					{Repo: objectTestRepo, RepositoryID: objectTestRepositoryID, DefaultBranch: "main"},
				}})
			}
			fake.put(objectTestIndexName(), readObjectGolden(t, "index"))
			consumer := Consumer{Objects: store, Buckets: BucketPair{fixtureTestRegion: objectTestBucket}}

			if err := consumer.WithdrawFixture(t.Context(), test.repo, test.engine, objectTestOtherGeneration); err != nil {
				t.Fatalf("WithdrawFixture: %v", err)
			}
			index, _, err := store.ReadIndex(t.Context(), objectTestBucket, objectTestRepo, objectTestRepositoryID, objectTestEngineHash)
			if err != nil {
				t.Fatal(err)
			}
			wantWithdrawn := []string{objectTestGeneration, objectTestOtherGeneration}
			if !slices.Equal(index.Withdrawn, wantWithdrawn) {
				t.Errorf("withdrawals = %v, want %v", index.Withdrawn, wantWithdrawn)
			}
			if len(index.Entries) != 2 || index.Entries[1].Generation != objectTestOtherGeneration || !index.Entries[1].Withdrawn {
				t.Errorf("index entries = %+v, want the requested generation marked withdrawn", index.Entries)
			}
		})
	}
}

func TestFindFixtureRejectsAmbiguousGeneration(t *testing.T) {
	const otherRepositoryID = 987654321
	for _, otherRepo := range []string{"github.com/example/other", objectTestRepo} {
		t.Run(otherRepo, func(t *testing.T) {
			fake, store := newObjectTestStore(t)
			serveFixtureObjectList(fake)
			golden := readObjectGolden(t, "index")
			fake.put(objectTestIndexName(), golden)
			otherName := "v1/" + otherRepo + "/repositories/987654321/engines/" + objectTestEngineHash + "/index.json"
			other := bytes.ReplaceAll(golden, []byte(objectTestRepo), []byte(otherRepo))
			other = bytes.ReplaceAll(other, []byte(strconv.Itoa(objectTestRepositoryID)), []byte(strconv.Itoa(otherRepositoryID)))
			fake.put(otherName, other)
			consumer := Consumer{Objects: store, Buckets: BucketPair{fixtureTestRegion: objectTestBucket}}

			err := consumer.WithdrawFixture(t.Context(), "", "", objectTestOtherGeneration)
			if err == nil || !strings.Contains(err.Error(), "more than one repository and engine") {
				t.Fatalf("WithdrawFixture: %v, want an ambiguous generation error", err)
			}
			for _, request := range fake.history() {
				if request.kind == "upload" {
					t.Errorf("ambiguous withdrawal attempted a write to %s", request.name)
				}
			}
		})
	}
}

func TestWithdrawFixtureUsesListedRepositoryID(t *testing.T) {
	fake, store := newObjectTestStore(t)
	serveFixtureObjectList(fake)
	golden := readObjectGolden(t, "index")
	fake.put(objectTestIndexName(), golden)
	const otherID = 987654321
	otherIndex := "v1/" + objectTestRepo + "/repositories/987654321/engines/" + objectTestEngineHash + "/index.json"
	other := bytes.ReplaceAll(golden, []byte(strconv.Itoa(objectTestRepositoryID)), []byte(strconv.Itoa(otherID)))
	fake.put(otherIndex, other)
	fake.putJSON(SourcesObjectName, Sources{Revision: 1, Sources: []Source{
		{Repo: objectTestRepo, RepositoryID: objectTestRepositoryID, DefaultBranch: "main"},
	}})
	consumer := Consumer{Objects: store, Buckets: BucketPair{fixtureTestRegion: objectTestBucket}}

	if err := consumer.WithdrawFixture(t.Context(), objectTestRepo, "", objectTestOtherGeneration); err != nil {
		t.Fatalf("WithdrawFixture: %v", err)
	}
	uploads := 0
	for _, request := range fake.history() {
		if request.name == otherIndex {
			t.Errorf("withdrawal accessed the unlisted repository ID: %+v", request)
		}
		if request.kind == "upload" && request.name == objectTestIndexName() {
			uploads++
		}
	}
	if uploads != 1 {
		t.Fatalf("withdrawal attempted %d writes to the listed repository ID, want 1", uploads)
	}
}

func TestWithdrawFixtureIgnoresNoncanonicalIndexKeys(t *testing.T) {
	fake, store := newObjectTestStore(t)
	serveFixtureObjectList(fake)
	golden := readObjectGolden(t, "index")
	for _, prefix := range []string{
		"v1/" + objectTestRepo + "/engines/",
		"v1/" + objectTestRepo + "/repositories/+123456789/engines/",
	} {
		fake.put(prefix+objectTestEngineHash+"/index.json", golden)
	}
	consumer := Consumer{Objects: store, Buckets: BucketPair{fixtureTestRegion: objectTestBucket}}

	err := consumer.WithdrawFixture(t.Context(), "", "", objectTestOtherGeneration)
	if err == nil || !strings.Contains(err.Error(), "no index found for generation") {
		t.Fatalf("WithdrawFixture: %v, want no matching index", err)
	}
	if history := fake.history(); len(history) != 0 {
		t.Fatalf("withdrawal read or wrote objects from noncanonical index keys: %v", history)
	}
}

func TestWithdrawFixtureRejectsUnlistedExplicitRepository(t *testing.T) {
	fake, store := newObjectTestStore(t)
	fake.put(objectTestIndexName(), readObjectGolden(t, "index"))
	fake.putJSON(SourcesObjectName, Sources{Revision: 1, Sources: []Source{}})
	consumer := Consumer{Objects: store, Buckets: BucketPair{fixtureTestRegion: objectTestBucket}}

	err := consumer.WithdrawFixture(t.Context(), objectTestRepo, objectTestEngineHash, objectTestOtherGeneration)
	if err == nil || !strings.Contains(err.Error(), "not in the test source list") {
		t.Fatalf("WithdrawFixture: %v, want a source-list error", err)
	}
	history := fake.history()
	if len(history) != 1 || history[0].kind != "media" || history[0].name != SourcesObjectName {
		t.Fatalf("withdrawal requests = %v, want a source-list read only", history)
	}
}

func serveFixtureObjectList(fake *objectTestServer) {
	fake.handleRequest = func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != http.MethodGet || r.URL.Path != "/storage/v1/b/"+objectTestBucket+"/o" {
			return false
		}
		query := r.URL.Query()
		fake.mu.Lock()
		defer fake.mu.Unlock()
		items := make([]map[string]string, 0)
		for _, name := range slices.Sorted(maps.Keys(fake.live)) {
			if !strings.HasPrefix(name, query.Get("prefix")) {
				continue
			}
			if pattern := query.Get("matchGlob"); pattern != "" {
				match, err := path.Match(pattern, name)
				if err != nil {
					storageTestHTTPError(w, http.StatusBadRequest, err.Error())
					return true
				}
				if !match {
					continue
				}
			}
			generation := fake.live[name]
			raw := fake.objects[name][generation]
			items = append(items, map[string]string{
				"bucket": objectTestBucket, "name": name, "generation": strconv.FormatInt(generation, 10),
				"size": strconv.Itoa(len(raw)), "crc32c": storageTestCRC(raw), "contentType": "application/octet-stream",
			})
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"items": items})
		return true
	}
}
