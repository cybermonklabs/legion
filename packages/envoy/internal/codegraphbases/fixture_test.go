package codegraphbases

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"cloud.google.com/go/storage"
	"google.golang.org/api/googleapi"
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

			index, _, err := store.ReadIndex(t.Context(), objectTestBucket, objectTestRepo, objectTestRepositoryID, wantEngine.Hash)
			if err != nil {
				t.Fatal(err)
			}
			if index.Engine.Release != wantEngine.Release || !maps.Equal(index.Engine.Settings, wantEngine.Settings) {
				t.Errorf("published index engine = %+v, want %+v", index.Engine, wantEngine)
			}
			if len(index.Entries) != 1 || index.Entries[0].Generation != objectTestGeneration || index.Entries[0].RepositoryID != objectTestRepositoryID {
				t.Fatalf("published index entries = %+v, want one entry for %s", index.Entries, objectTestGeneration)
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

func TestPublishFixtureRequiresRepositoryInventory(t *testing.T) {
	for _, state := range []string{"regular files only", "repository without generation", "complete fixture"} {
		t.Run(state, func(t *testing.T) {
			engineStore := t.TempDir()
			lifecycleWrite(t, filepath.Join(engineStore, "custom-engine.json"), `{}`)
			lifecycleWrite(t, filepath.Join(engineStore, "sources.json"), `{"revision":1,"sources":[]}`)
			bases := filepath.Join(engineStore, objectTestRepo, "bases")
			switch state {
			case "repository without generation":
				if err := os.MkdirAll(bases, 0700); err != nil {
					t.Fatal(err)
				}
			case "complete fixture":
				lifecycleWrite(t, filepath.Join(bases, objectTestGeneration, "manifest.json"), string(readObjectGolden(t, "manifest")))
				lifecycleWrite(t, filepath.Join(bases, objectTestGeneration, "codegraph.db"), "sealed fixture database")
			}
			fake, store := newObjectTestStore(t)
			fake.putJSON(objectTestIndexName(), Index{Engine: objectTestEngine()})
			consumer := Consumer{Objects: store, Buckets: BucketPair{fixtureTestRegion: objectTestBucket}}
			got, err := consumer.PublishFixture(t.Context(), "", engineStore, objectTestGeneration, nil)
			switch state {
			case "regular files only":
				if err == nil || !strings.Contains(err.Error(), "UNKNOWN") || !strings.Contains(err.Error(), engineStore) {
					t.Errorf("empty fixture inventory did not report UNKNOWN for %s: %+v, %v", engineStore, got, err)
				}
			case "repository without generation":
				if err == nil || strings.Contains(err.Error(), "UNKNOWN") || !strings.Contains(err.Error(), "found 0") {
					t.Errorf("readable repository with no matching generation: %+v, %v", got, err)
				}
			case "complete fixture":
				if err != nil || got.Generation != objectTestGeneration || got.Repo != objectTestRepo || got.Buckets[fixtureTestRegion] != "ok" {
					t.Errorf("discovery alongside regular files failed: %+v, %v", got, err)
				}
				return
			}
			if history := fake.history(); len(history) != 0 {
				t.Errorf("incomplete fixture discovery made storage requests: %v", history)
			}
		})
	}
}

func TestPublishFixtureRefusesOpaqueEngineStore(t *testing.T) {
	targetParent, linkParent := t.TempDir(), t.TempDir()
	root := filepath.Join(targetParent, "engine-store")
	for _, engineStore := range []string{root, targetParent, linkParent} {
		sealed := filepath.Join(engineStore, objectTestRepo, "bases", objectTestGeneration)
		lifecycleWrite(t, filepath.Join(sealed, "manifest.json"), string(readObjectGolden(t, "manifest")))
		lifecycleWrite(t, filepath.Join(sealed, "codegraph.db"), "sealed database fixture data")
	}
	link := filepath.Join(linkParent, "linked-engine-store")
	if err := os.Symlink(root, link); err != nil {
		t.Fatal(err)
	}
	ancestor := filepath.Join(t.TempDir(), "linked-ancestor")
	if err := os.Symlink(targetParent, ancestor); err != nil {
		t.Fatal(err)
	}
	separator := string(os.PathSeparator)
	for _, address := range []struct{ name, repo string }{
		{name: "discovery"},
		{name: "explicit", repo: objectTestRepo},
	} {
		t.Run(address.name, func(t *testing.T) {
			for _, tc := range []struct {
				name, engineStore, refusal string
			}{
				{name: "real root", engineStore: root},
				{name: "real root with slash", engineStore: root + separator},
				{name: "real root with dot", engineStore: root + separator + "."},
				{name: "symlinked ancestor", engineStore: filepath.Join(ancestor, "engine-store")},
				{name: "symlink", engineStore: link, refusal: "not a directory"},
				{name: "symlink with slash", engineStore: link + separator, refusal: "not a directory"},
				{name: "symlink with dot", engineStore: link + separator + ".", refusal: "not a directory"},
				{name: "symlink with parent traversal", engineStore: link + separator + "..", refusal: "parent component"},
			} {
				t.Run(tc.name, func(t *testing.T) {
					fake, store := newObjectTestStore(t)
					fake.putJSON(objectTestIndexName(), Index{Engine: objectTestEngine()})
					c := Consumer{Objects: store, Buckets: BucketPair{fixtureTestRegion: objectTestBucket}}
					got, err := c.PublishFixture(t.Context(), address.repo, tc.engineStore, objectTestGeneration, nil)
					if tc.refusal == "" {
						if err != nil || got.Repo != objectTestRepo || got.Generation != objectTestGeneration || got.Buckets[fixtureTestRegion] != "ok" {
							t.Fatalf("valid fixture root failed publication: %+v, %v", got, err)
						}
						return
					}
					if !errors.Is(err, ErrObjectIntegrity) || !strings.Contains(err.Error(), link) ||
						!strings.Contains(err.Error(), tc.refusal) || got.Generation != "" {
						t.Errorf("PublishFixture did not refuse opaque engine store %s: %+v, %v", tc.engineStore, got, err)
					}
					if history := fake.history(); len(history) != 0 {
						t.Errorf("symlink engine store reached object storage: %v", history)
					}
				})
			}
		})
	}
}

func TestPublishFixtureDiscoveryRequiresReadableInventory(t *testing.T) {
	const hiddenRepo = "github.com/restricted/widget"
	const hiddenRepositoryID = 987654321
	engineStore := t.TempDir()
	golden := readObjectGolden(t, "manifest")
	hiddenManifest := bytes.ReplaceAll(golden, []byte(objectTestRepo), []byte(hiddenRepo))
	hiddenManifest = bytes.ReplaceAll(hiddenManifest, []byte(strconv.Itoa(objectTestRepositoryID)), []byte(strconv.Itoa(hiddenRepositoryID)))
	for _, fixture := range []struct {
		repo         string
		repositoryID int64
		manifest     []byte
	}{
		{objectTestRepo, objectTestRepositoryID, golden},
		{hiddenRepo, hiddenRepositoryID, hiddenManifest},
	} {
		dir := filepath.Join(engineStore, fixture.repo, "bases", objectTestGeneration)
		lifecycleWrite(t, filepath.Join(dir, "manifest.json"), string(fixture.manifest))
		lifecycleWrite(t, filepath.Join(dir, "codegraph.db"), "sealed database fixture data")
		got, _, err := ReadSealedGeneration(dir)
		if err != nil || got.Repo != fixture.repo || got.RepositoryID != fixture.repositoryID || got.Generation != objectTestGeneration {
			t.Fatalf("sealed discovery fixture for %s: %+v, %v", fixture.repo, got, err)
		}
	}
	hiddenOwner := filepath.Join(engineStore, filepath.Dir(hiddenRepo))
	visibleManifest := filepath.Join(engineStore, objectTestRepo, "bases", objectTestGeneration, "manifest.json")
	pattern := filepath.Join(engineStore, "*", "*", "*", "bases", objectTestGeneration, "manifest.json")

	for _, state := range []string{"readable_ambiguity", "unreadable_discovery", "explicit_repo"} {
		t.Run(state, func(t *testing.T) {
			if state == "unreadable_discovery" && os.Geteuid() == 0 {
				t.Skip("requires an unprivileged worker to deny directory enumeration")
			}
			if state != "readable_ambiguity" {
				if err := os.Chmod(hiddenOwner, 0100); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					if err := os.Chmod(hiddenOwner, 0700); err != nil {
						t.Error(err)
					}
				})
			}
			if state == "unreadable_discovery" {
				if _, err := os.ReadDir(hiddenOwner); !errors.Is(err, os.ErrPermission) {
					t.Fatalf("fixture os.ReadDir(%s) as UID %d = %v, want permission denied", hiddenOwner, os.Geteuid(), err)
				}
				if matches, err := filepath.Glob(pattern); err != nil || !slices.Equal(matches, []string{visibleManifest}) {
					t.Fatalf("legacy filepath.Glob = %v, %v, want only %s", matches, err, visibleManifest)
				}
				t.Logf("UID %d: os.ReadDir denied at %s and legacy filepath.Glob found only %s", os.Geteuid(), hiddenOwner, visibleManifest)
			}

			fake, store := newObjectTestStore(t)
			fake.putJSON(objectTestIndexName(), Index{Engine: objectTestEngine()})
			consumer := Consumer{Objects: store, Buckets: BucketPair{fixtureTestRegion: objectTestBucket}}
			repo := ""
			if state == "explicit_repo" {
				repo = objectTestRepo
			}
			result, err := consumer.PublishFixture(t.Context(), repo, engineStore, objectTestGeneration, nil)
			switch state {
			case "readable_ambiguity":
				if err == nil || !strings.Contains(err.Error(), "found 2") {
					t.Errorf("PublishFixture with two readable matches = %+v, %v, want a two-match ambiguity", result, err)
				}
			case "unreadable_discovery":
				if !errors.Is(err, os.ErrPermission) || !strings.Contains(err.Error(), hiddenOwner) {
					t.Errorf("PublishFixture lost discovery permission error for %s: publication=%+v, err=%v", hiddenOwner, result, err)
				}
			case "explicit_repo":
				if err != nil || result.Repo != objectTestRepo || result.Engine != objectTestEngineHash ||
					result.Generation != objectTestGeneration || !maps.Equal(result.Buckets, map[string]string{fixtureTestRegion: "ok"}) {
					t.Fatalf("explicit PublishFixture = %+v, %v, want a published fixture", result, err)
				}
				index, _, err := store.ReadIndex(t.Context(), objectTestBucket, objectTestRepo, objectTestRepositoryID, objectTestEngineHash)
				if err != nil || len(index.Entries) != 1 || index.Entries[0].Generation != objectTestGeneration ||
					index.Entries[0].RepositoryID != objectTestRepositoryID {
					t.Fatalf("explicitly published fixture index = %+v, %v", index, err)
				}
				return
			}
			if history := fake.history(); len(history) != 0 {
				t.Errorf("PublishFixture reached object storage after incomplete or ambiguous discovery: %v", history)
			}
		})
	}
}

func TestPublishFixtureReportsCancellationBeforeDatabaseRead(t *testing.T) {
	engineStore := t.TempDir()
	dir := filepath.Join(engineStore, objectTestRepo, "bases", objectTestGeneration)
	lifecycleWrite(t, filepath.Join(dir, "manifest.json"), string(readObjectGolden(t, "manifest")))
	if err := os.Mkdir(filepath.Join(dir, "codegraph.db"), 0700); err != nil {
		t.Fatal(err)
	}
	fake, objects := newObjectTestStore(t)
	c := Consumer{Objects: objects, Buckets: BucketPair{fixtureTestRegion: objectTestBucket}}
	_, err := c.PublishFixture(t.Context(), objectTestRepo, engineStore, objectTestGeneration, nil)
	if err == nil || errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "codegraph.db") {
		t.Fatalf("live fixture did not reach its unreadable database: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := c.PublishFixture(ctx, objectTestRepo, engineStore, objectTestGeneration, nil); !errors.Is(err, context.Canceled) {
		t.Errorf("canceled fixture read reported a database failure: %v", err)
	}
	if requests := fake.history(); len(requests) != 0 {
		t.Errorf("unreadable fixture performed object requests: %v", requests)
	}
}

// Ruling 104: an index lost after a fixture seeded the chain in a bucket stays lost. A later fixture
// publication refuses that bucket as UNKNOWN, names the bucket and nothing from the repository, and
// writes nothing there. A bucket with neither an index nor a seed receipt still gets its first index.
func TestPublishFixtureRefusesLostIndexBesideSeedReceipt(t *testing.T) {
	fake, store := newObjectTestStore(t)
	serveFixtureObjectList(fake)
	engine := objectTestEngine()
	consumer := Consumer{Objects: store, Buckets: BucketPair{fixtureTestRegion: objectTestBucket}}
	engineStore := t.TempDir()
	sealFixtureGeneration(t, engineStore, objectTestGeneration, objectTestCommit)
	sealFixtureGeneration(t, engineStore, objectTestOtherGeneration, strings.Repeat("c", 40))

	first, err := consumer.PublishFixture(t.Context(), objectTestRepo, engineStore, objectTestGeneration, &engine)
	if err != nil || first.Buckets[fixtureTestRegion] != "ok" {
		t.Fatalf("control: first fixture into a bucket with no index and no seed receipt = %+v, %v", first, err)
	}
	receipts, err := store.ReadSeedReceipts(t.Context(), objectTestBucket, objectTestRepo, objectTestRepositoryID, engine.Hash)
	if err != nil || len(receipts) != 1 {
		t.Fatalf("seed receipts after the first fixture = %v, %v, want one", receipts, err)
	}
	fake.mu.Lock()
	delete(fake.live, objectTestIndexName())
	fake.mu.Unlock()

	start := len(fake.history())
	second, err := consumer.PublishFixture(t.Context(), objectTestRepo, engineStore, objectTestOtherGeneration, &engine)
	if err == nil || !strings.Contains(err.Error(), "UNKNOWN") || !strings.Contains(err.Error(), objectTestBucket) ||
		strings.Contains(err.Error(), objectTestRepo) || strings.Contains(err.Error(), objectTestGeneration) ||
		second.Buckets[fixtureTestRegion] == "ok" {
		t.Fatalf("fixture after the index was lost beside a seed receipt = %+v, %v; want an UNKNOWN refusal naming %s and neither %s nor %s",
			second, err, objectTestBucket, objectTestRepo, objectTestGeneration)
	}
	for _, request := range fake.history()[start:] {
		if request.kind == "upload" {
			t.Errorf("refused fixture wrote %s", request.name)
		}
	}
	if _, _, err := store.ReadIndex(t.Context(), objectTestBucket, objectTestRepo, objectTestRepositoryID, engine.Hash); !errors.Is(err, storage.ErrObjectNotExist) {
		t.Fatalf("index after the refused fixture: %v, want it still missing", err)
	}
}

// An index that a fixture publication found in a bucket can be lost before the publication appends to
// it. The publication creates only where it found neither an index nor a seed receipt, so it refuses
// that bucket and leaves the index missing.
func TestPublishFixtureKeepsIndexLostDuringPublicationMissing(t *testing.T) {
	fake, store := newObjectTestStore(t)
	serveFixtureObjectList(fake)
	engine := objectTestEngine()
	consumer := Consumer{Objects: store, Buckets: BucketPair{fixtureTestRegion: objectTestBucket}}
	engineStore := t.TempDir()
	sealFixtureGeneration(t, engineStore, objectTestGeneration, objectTestCommit)
	sealFixtureGeneration(t, engineStore, objectTestOtherGeneration, strings.Repeat("c", 40))
	if first, err := consumer.PublishFixture(t.Context(), objectTestRepo, engineStore, objectTestGeneration, &engine); err != nil || first.Buckets[fixtureTestRegion] != "ok" {
		t.Fatalf("first fixture = %+v, %v", first, err)
	}

	indexPath := "/storage/v1/b/" + objectTestBucket + "/o/" + objectTestIndexName()
	listing := fake.handleRequest
	indexReads := 0
	fake.handleRequest = func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method == http.MethodGet && r.URL.Path == indexPath && r.URL.Query().Get("alt") == "media" {
			fake.mu.Lock()
			indexReads++
			if indexReads == 2 {
				// The read after the one that found the index.
				delete(fake.live, objectTestIndexName())
			}
			fake.mu.Unlock()
		}
		return listing(w, r)
	}
	start := len(fake.history())
	second, err := consumer.PublishFixture(t.Context(), objectTestRepo, engineStore, objectTestOtherGeneration, &engine)
	fake.mu.Lock()
	reads := indexReads
	fake.mu.Unlock()
	if reads < 2 {
		t.Fatalf("fixture read the index %d times, so the loss was never injected: %+v, %v", reads, second, err)
	}
	if err == nil || second.Buckets[fixtureTestRegion] == "ok" {
		t.Fatalf("fixture whose index was lost after its first read = %+v, %v; want a refusal", second, err)
	}
	for _, request := range fake.history()[start:] {
		if request.kind == "upload" {
			t.Errorf("refused fixture wrote %s", request.name)
		}
	}
	if _, _, err := store.ReadIndex(t.Context(), objectTestBucket, objectTestRepo, objectTestRepositoryID, engine.Hash); !errors.Is(err, storage.ErrObjectNotExist) {
		t.Fatalf("index after the refused fixture: %v, want it still missing", err)
	}
}

// A failed seed receipt listing is no evidence that a bucket without an index holds no seed receipt.
// The fixture refuses that bucket with the listing error and writes nothing there.
func TestPublishFixtureRefusesBucketWhoseSeedReceiptsCannotBeListed(t *testing.T) {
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
	engine := objectTestEngine()
	consumer := Consumer{Objects: store, Buckets: BucketPair{fixtureTestRegion: objectTestBucket}}
	engineStore := t.TempDir()
	sealFixtureGeneration(t, engineStore, objectTestGeneration, objectTestCommit)

	publication, err := consumer.PublishFixture(t.Context(), objectTestRepo, engineStore, objectTestGeneration, &engine)
	fake.mu.Lock()
	denied := listings
	fake.mu.Unlock()
	if denied == 0 {
		t.Fatalf("fixture never listed the seed receipts, so the listing failure was never injected: %+v, %v", publication, err)
	}
	if err == nil || !strings.Contains(err.Error(), denial) || !strings.Contains(err.Error(), objectTestBucket) {
		t.Errorf("fixture whose seed receipts could not be listed = %+v, %v; want a refusal of %s with %q", publication, err, objectTestBucket, denial)
	}
	for _, request := range fake.history() {
		if request.kind == "upload" {
			t.Errorf("refused fixture wrote %s", request.name)
		}
	}
	if _, _, err := store.ReadIndex(t.Context(), objectTestBucket, objectTestRepo, objectTestRepositoryID, engine.Hash); !errors.Is(err, storage.ErrObjectNotExist) {
		t.Errorf("index after the refused fixture: %v, want it missing", err)
	}
}

// Ruling 208: two first seeders of one chain both find neither an index nor a seed receipt in a bucket,
// and the first create of the index wins. The second create, made only if the index does not exist,
// fails its precondition. That failure refuses the bucket: the second seeder makes no further index
// request, and the winner's index stays the only index version.
func TestPublishFixtureRefusesCreateLostToConcurrentFirstSeed(t *testing.T) {
	for _, arm := range []struct{ name, loserCommit string }{
		{name: "other_commit", loserCommit: strings.Repeat("c", 40)},
		{name: "same_commit", loserCommit: objectTestCommit},
	} {
		t.Run(arm.name, func(t *testing.T) {
			fake, store := newObjectTestStore(t)
			serveFixtureObjectList(fake)
			engine := objectTestEngine()
			consumer := Consumer{Objects: store, Buckets: BucketPair{fixtureTestRegion: objectTestBucket}}
			engineStore := t.TempDir()
			winnerGeneration, loserGeneration := objectTestGeneration, objectTestOtherGeneration
			sealFixtureGeneration(t, engineStore, winnerGeneration, objectTestCommit)
			sealFixtureGeneration(t, engineStore, loserGeneration, arm.loserCommit)

			indexName := objectTestIndexName()
			indexPath := "/storage/v1/b/" + objectTestBucket + "/o/" + indexName
			listing := fake.handleRequest
			type seed struct {
				publication FixturePublication
				err         error
				generation  int64
				body        []byte
			}
			winner := make(chan seed, 1)
			indexReads := 0
			fake.handleRequest = func(w http.ResponseWriter, r *http.Request) bool {
				if r.Method != http.MethodGet || r.URL.Path != indexPath || r.URL.Query().Get("alt") != "media" {
					return listing(w, r)
				}
				fake.mu.Lock()
				indexReads++
				read := indexReads
				fake.mu.Unlock()
				if read != 2 {
					return listing(w, r)
				}
				response := httptest.NewRecorder()
				fake.mu.Lock()
				fake.serveLocked(response, r)
				fake.mu.Unlock()
				publication, err := consumer.PublishFixture(t.Context(), objectTestRepo, engineStore, winnerGeneration, &engine)
				fake.mu.Lock()
				generation := fake.live[indexName]
				winner <- seed{publication: publication, err: err, generation: generation, body: fake.objects[indexName][generation]}
				fake.mu.Unlock()
				for key, values := range response.Header() {
					w.Header()[key] = values
				}
				w.WriteHeader(response.Code)
				_, _ = response.Body.WriteTo(w)
				return true
			}

			loser, loserErr := consumer.PublishFixture(t.Context(), objectTestRepo, engineStore, loserGeneration, &engine)
			var won seed
			select {
			case won = <-winner:
			default:
				t.Fatalf("second seeder never reached the index read inside its index update: %+v, %v", loser, loserErr)
			}
			if won.err != nil || won.publication.Buckets[fixtureTestRegion] != "ok" || won.generation <= 0 {
				t.Fatalf("control: winning first seeder = %+v, %v with index generation %d; want it to create the index", won.publication, won.err, won.generation)
			}

			fake.mu.Lock()
			versions := len(fake.objects[indexName])
			live := fake.live[indexName]
			liveBody := fake.objects[indexName][live]
			requests := slices.Clone(fake.requests)
			fake.mu.Unlock()
			if versions != 1 || live != won.generation || !bytes.Equal(liveBody, won.body) {
				t.Errorf("index after the race has %d versions and live generation %d; want only the winner's generation %d with its bytes", versions, live, won.generation)
			}
			index, _, err := store.ReadIndex(t.Context(), objectTestBucket, objectTestRepo, objectTestRepositoryID, engine.Hash)
			if err != nil || index.Engine.Hash != engine.Hash || len(index.Entries) != 1 ||
				index.Entries[0].Generation != winnerGeneration || index.Entries[0].Commit != objectTestCommit {
				t.Errorf("index after the race = %+v, %v; want only %s at %s", index, err, winnerGeneration, objectTestCommit)
			}
			var creates []int
			for i, request := range requests {
				if request == (storageTestRequest{kind: "upload", name: indexName, generation: "0"}) {
					creates = append(creates, i)
				}
			}
			if len(creates) != 2 {
				t.Fatalf("%d index writes made only if the index does not exist in %v; want the winner's and the second seeder's", len(creates), requests)
			}
			for _, request := range requests[creates[1]+1:] {
				if request.name == indexName {
					t.Errorf("second seeder made index request %+v after its create", request)
				}
			}
			var apiErr *googleapi.Error
			if loserErr == nil || !errors.As(loserErr, &apiErr) || apiErr.Code != http.StatusPreconditionFailed || !strings.Contains(loserErr.Error(), objectTestBucket) {
				t.Errorf("second seeder = %+v, %v; want a refusal of %s that carries the precondition failure of its create", loser, loserErr, objectTestBucket)
			}
		})
	}
}

// Ruling 104: each fixture publication leaves a seed receipt that names its generation in the bucket,
// where it creates the index and also where the index already lists the generation without a receipt.
func TestPublishFixtureLeavesSeedReceipt(t *testing.T) {
	for _, listed := range []bool{false, true} {
		name := "new_index"
		if listed {
			name = "listed_generation"
		}
		t.Run(name, func(t *testing.T) {
			fake, store := newObjectTestStore(t)
			serveFixtureObjectList(fake)
			engine := objectTestEngine()
			consumer := Consumer{Objects: store, Buckets: BucketPair{fixtureTestRegion: objectTestBucket}}
			engineStore := t.TempDir()
			sealFixtureGeneration(t, engineStore, objectTestGeneration, objectTestCommit)
			readReceipts := func() map[string]string {
				t.Helper()
				receipts, err := store.ReadSeedReceipts(t.Context(), objectTestBucket, objectTestRepo, objectTestRepositoryID, engine.Hash)
				if err != nil {
					t.Fatalf("ReadSeedReceipts: %v", err)
				}
				return receipts
			}
			if listed {
				// The index lists the generation, and its receipt is gone.
				if _, err := consumer.PublishFixture(t.Context(), objectTestRepo, engineStore, objectTestGeneration, &engine); err != nil {
					t.Fatal(err)
				}
				receipts := readReceipts()
				if len(receipts) != 1 {
					t.Fatalf("seed receipts after the first fixture = %v, want one", receipts)
				}
				fake.mu.Lock()
				for receipt := range receipts {
					delete(fake.live, strings.TrimPrefix(receipt, "gs://"+objectTestBucket+"/"))
				}
				fake.mu.Unlock()
				if receipts := readReceipts(); len(receipts) != 0 {
					t.Fatalf("seed receipts after their removal = %v", receipts)
				}
			}
			if _, err := consumer.PublishFixture(t.Context(), objectTestRepo, engineStore, objectTestGeneration, &engine); err != nil {
				t.Fatal(err)
			}
			if got := slices.Collect(maps.Values(readReceipts())); !slices.Equal(got, []string{objectTestGeneration}) {
				t.Fatalf("seed receipts after the fixture name %v, want only %s", got, objectTestGeneration)
			}
		})
	}
}

// sealFixtureGeneration writes the golden manifest, renamed to generation at commit, and a database
// into engineStore.
func sealFixtureGeneration(t *testing.T, engineStore, generation, commit string) {
	t.Helper()
	var manifest map[string]json.RawMessage
	if err := json.Unmarshal(readObjectGolden(t, "manifest"), &manifest); err != nil {
		t.Fatal(err)
	}
	manifest["generation"] = json.RawMessage(strconv.Quote(generation))
	manifest["commit"] = json.RawMessage(strconv.Quote(commit))
	body, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	sealed := filepath.Join(engineStore, objectTestRepo, "bases", generation)
	lifecycleWrite(t, filepath.Join(sealed, "manifest.json"), string(body))
	lifecycleWrite(t, filepath.Join(sealed, "codegraph.db"), "sealed database of "+generation)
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
