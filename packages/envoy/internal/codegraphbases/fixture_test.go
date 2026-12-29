package codegraphbases

import (
	"bytes"
	"encoding/json"
	"maps"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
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
			indexName := "v1/" + objectTestRepo + "/engines/" + wantEngine.Hash + "/index.json"
			fake.putJSON(indexName, Index{Engine: wantEngine})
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

			index, _, err := store.ReadIndex(t.Context(), objectTestBucket, objectTestRepo, wantEngine.Hash)
			if err != nil {
				t.Fatal(err)
			}
			if index.Engine.Release != wantEngine.Release || !maps.Equal(index.Engine.Settings, wantEngine.Settings) {
				t.Errorf("published index engine = %+v, want %+v", index.Engine, wantEngine)
			}
			if len(index.Entries) != 1 || index.Entries[0].Generation != objectTestGeneration {
				t.Fatalf("published index entries = %+v, want one entry for %s", index.Entries, objectTestGeneration)
			}
			staging := t.TempDir()
			if _, err := store.Download(t.Context(), objectTestBucket, objectTestRepo, wantEngine.Hash, index.Entries[0], staging); err != nil {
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
		{name: "bucket discovery"},
	} {
		t.Run(test.name, func(t *testing.T) {
			fake, store := newObjectTestStore(t)
			if test.repo == "" {
				serveFixtureObjectList(fake)
			}
			fake.put(objectTestIndexName(), readObjectGolden(t, "index"))
			consumer := Consumer{Objects: store, Buckets: BucketPair{fixtureTestRegion: objectTestBucket}}

			if err := consumer.WithdrawFixture(t.Context(), test.repo, test.engine, objectTestOtherGeneration); err != nil {
				t.Fatalf("WithdrawFixture: %v", err)
			}
			index, _, err := store.ReadIndex(t.Context(), objectTestBucket, objectTestRepo, objectTestEngineHash)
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
	fake, store := newObjectTestStore(t)
	serveFixtureObjectList(fake)
	const otherRepo = "github.com/example/other"
	golden := readObjectGolden(t, "index")
	fake.put(objectTestIndexName(), golden)
	otherName := "v1/" + otherRepo + "/engines/" + objectTestEngineHash + "/index.json"
	fake.put(otherName, bytes.ReplaceAll(golden, []byte(objectTestRepo), []byte(otherRepo)))
	consumer := Consumer{Objects: store, Buckets: BucketPair{fixtureTestRegion: objectTestBucket}}

	repo, engine, err := consumer.findFixture(t.Context(), "", "", objectTestOtherGeneration)
	if err == nil || !strings.Contains(err.Error(), "more than one repository and engine") || repo != "" || engine.Hash != "" {
		t.Fatalf("findFixture = %q, %+v, %v, want an ambiguous generation error", repo, engine, err)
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
