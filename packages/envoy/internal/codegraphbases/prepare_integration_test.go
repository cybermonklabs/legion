package codegraphbases

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"cloud.google.com/go/storage"
	"github.com/sjawhar/envoy/fixtureenv"
)

func initConsumerGitFixture(t *testing.T, checkout string) {
	t.Helper()
	fixtureenv.Unset(t,
		"GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_CONFIG", "GIT_CONFIG_PARAMETERS", "GIT_CONFIG_COUNT",
		"GIT_OBJECT_DIRECTORY", "GIT_DIR", "GIT_WORK_TREE", "GIT_IMPLICIT_WORK_TREE",
		"GIT_GRAFT_FILE", "GIT_INDEX_FILE", "GIT_NO_REPLACE_OBJECTS", "GIT_REPLACE_REF_BASE",
		"GIT_PREFIX", "GIT_SHALLOW_FILE", "GIT_COMMON_DIR",
	)
	cmd := exec.CommandContext(t.Context(), "git", "init", "--quiet")
	cmd.Dir = checkout
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, output)
	}
}

func TestRefreshSourcesKeepsNewerRevisionWhenOldReadFinishesLate(t *testing.T) {
	fake, objects := newObjectTestStore(t)
	const sourcePath = "/storage/v1/b/example-bases/o/v1/sources.json"
	fetched, release := make(chan struct{}), make(chan struct{})
	var requests atomic.Int32
	fake.handleRequest = func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != sourcePath {
			return false
		}
		switch requests.Add(1) {
		case 1:
			close(fetched)
			select {
			case <-release:
				w.Header().Set("X-Goog-Generation", "4")
				_, _ = w.Write([]byte(`{"revision":4,"sources":[]}`))
			case <-r.Context().Done():
			}
		case 2:
			w.Header().Set("X-Goog-Generation", "5")
			_, _ = w.Write([]byte(`{"revision":5,"sources":[{"repo":"github.com/example/widget","repositoryId":123456789,"defaultBranch":"main"}]}`))
		default:
			storageTestHTTPError(w, http.StatusForbidden, "source list unavailable")
		}
		return true
	}
	t.Setenv("CODEGRAPH_BASES_IMAGE_LIST", filepath.Join(t.TempDir(), "absent.json"))
	engine := prepareContractIdentity(1000)
	c := Consumer{
		Root: t.TempDir(), Objects: objects, Buckets: BucketPair{"test": objectTestBucket},
		CodeGraph: lifecycleCLI(t, fmt.Sprintf(`printf '%%s\n' '{"engine":%s,"hash":%q}'`, engine.manifest, engine.index.Hash)),
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	type outcome struct {
		list Sources
		err  error
	}
	delayed := make(chan outcome, 1)
	go func() {
		list, err := c.refreshSources(ctx, engine.index.Hash, []string{objectTestBucket})
		delayed <- outcome{list, err}
	}()
	select {
	case <-fetched:
	case <-ctx.Done():
		t.Fatal("old source read never reached fake Cloud Storage")
	}
	newer, err := c.refreshSources(ctx, engine.index.Hash, []string{objectTestBucket})
	close(release)
	if err != nil || newer.Revision != 5 {
		t.Fatalf("newer refresh could not install revision 5 while the older read was blocked: %+v, %v", newer, err)
	}
	if got := <-delayed; got.err != nil || got.list.Revision != 5 {
		t.Fatalf("delayed refresh reported %+v, want installed revision 5", got)
	}
	checkout, _ := prepareContractCheckout(t)
	prepareContractGit(t, checkout, "remote", "add", "origin", "https://github.com/example/widget.git")
	if result, err := c.Prepare(t.Context(), checkout); !errors.Is(err, ErrBaseMissing) {
		t.Fatalf("prepare during the source outage = %+v, %v, want base-missing for the newly listed checkout", result, err)
	}
	config, err := readJSONFile[sharedConfig](filepath.Join(c.Root, "shared.json"))
	if err != nil || config.ListRevision != 5 {
		t.Fatalf("installed configuration = %+v, %v, want revision 5", config, err)
	}
}

func TestRefreshSourcesRejectsConflictingEqualRevision(t *testing.T) {
	fake, objects := newObjectTestStore(t)
	t.Setenv("CODEGRAPH_BASES_IMAGE_LIST", filepath.Join(t.TempDir(), "absent.json"))
	c := Consumer{Root: t.TempDir(), Objects: objects, Buckets: BucketPair{"test": objectTestBucket}}
	engine := strings.Repeat("a", 64)
	fake.put(SourcesObjectName, []byte(`{"revision":5,"sources":[{"repo":"github.com/example/widget","repositoryId":123456789,"defaultBranch":"main"}]}`))
	if _, err := c.refreshSources(t.Context(), engine, []string{objectTestBucket}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(c.Root, "shared.json")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	fake.put(SourcesObjectName, []byte(`{"revision":5,"sources":[{"repo":"github.com/example/widget","repositoryId":123456790,"defaultBranch":"main"}]}`))
	got, err := c.refreshSources(t.Context(), engine, []string{objectTestBucket})
	if err == nil || got.Revision != 5 || len(got.Sources) != 1 || got.Sources[0].RepositoryID != 123456789 {
		t.Errorf("conflicting refresh = %+v, %v, want the installed list and a conflict", got, err)
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(after, before) {
		t.Fatalf("conflicting refresh changed shared.json to %s: %v", after, err)
	}
}

func TestRefreshSourcesRejectsCorruptLocalSourceLists(t *testing.T) {
	const (
		sharedName = "shared.json"
		imageName  = "baked-sources.json"
		malformed  = "{"
	)
	for _, tc := range []struct {
		name, corruptFile, malformedBody string
	}{
		{name: "absent_image_list"},
		{name: "corrupt_shared_configuration", corruptFile: sharedName, malformedBody: malformed},
		{name: "corrupt_baked_image_list", corruptFile: imageName, malformedBody: malformed},
		{name: "missing_shared_revision", corruptFile: sharedName, malformedBody: `{"repositories":[],"buckets":{"test":"example-bases"}}`},
		{name: "null_baked_revision", corruptFile: imageName, malformedBody: `{"revision":null,"sources":[],"buckets":{"test":"example-bases"}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake, objects := newObjectTestStore(t)
			fake.put(SourcesObjectName, []byte(`{"revision":5,"sources":[{"repo":"github.com/example/widget","repositoryId":123456789,"defaultBranch":"main"}]}`))
			c := Consumer{Root: t.TempDir(), Objects: objects, Buckets: BucketPair{"test": objectTestBucket}}
			engine := strings.Repeat("a", 64)
			shared := filepath.Join(c.Root, sharedName)
			before := fmt.Sprintf(`{"store":%q,"repositories":[],"listRevision":4,"buckets":{"test":"example-bases"}}`, filepath.Join(c.Root, engine))
			if tc.corruptFile == sharedName {
				before = tc.malformedBody
			}
			if err := os.WriteFile(shared, []byte(before), 0600); err != nil {
				t.Fatal(err)
			}
			image := filepath.Join(t.TempDir(), imageName)
			t.Setenv("CODEGRAPH_BASES_IMAGE_LIST", image)
			if tc.corruptFile == imageName {
				if err := os.WriteFile(image, []byte(tc.malformedBody), 0600); err != nil {
					t.Fatal(err)
				}
			}

			got, err := c.refreshSources(t.Context(), engine, []string{objectTestBucket})
			if tc.corruptFile != "" {
				if err == nil || !strings.Contains(err.Error(), tc.corruptFile) {
					t.Errorf("refresh = %+v, %v, want an error naming %s", got, err, tc.corruptFile)
				}
				if after, err := os.ReadFile(shared); err != nil || string(after) != before {
					t.Errorf("refresh changed shared.json to %q: %v, want %q", after, err, before)
				}
				return
			}
			if err != nil || got.Revision != 5 {
				t.Fatalf("refresh with absent image list = %+v, %v, want remote revision 5", got, err)
			}
			config, err := readJSONFile[sharedConfig](shared)
			if err != nil || config.ListRevision != 5 || len(config.Repositories) != 1 || config.Repositories[0].RepositoryID != 123456789 {
				t.Fatalf("installed configuration = %+v, %v, want the remote revision 5 and repository", config, err)
			}
		})
	}
}

func TestSourcesRefusesMalformedRegionalAuthority(t *testing.T) {
	for _, tc := range []struct {
		name, preferred string
	}{
		{name: "missing object"},
		{name: "missing revision", preferred: `{"sources":[]}`},
		{name: "invalid repository", preferred: `{"revision":9,"sources":[{"repo":"github.com/example/widget","repositoryId":0,"defaultBranch":"main"}]}`},
		{name: "wrong revision type", preferred: `{"revision":"9","sources":[]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const mirrorBucket = "example-bases-mirror"
			fake, objects := newObjectTestStore(t)
			mirror := publicationTimestampBucket(t, fake, mirrorBucket)
			putConsumerAuditSources(mirror, 1, objectTestRepositoryID)
			if tc.preferred != "" {
				fake.put(SourcesObjectName, []byte(tc.preferred))
			}
			useUnknownTestRegion(t)
			c := Consumer{Objects: objects, Buckets: BucketPair{"fixture-a": objectTestBucket, "fixture-b": mirrorBucket}}
			sources, err := c.Sources(t.Context(), true)
			if tc.preferred == "" {
				if err != nil || sources.Revision != 1 || len(sources.Sources) != 1 {
					t.Errorf("fallback from missing source list = %+v, %v, want mirror revision 1", sources, err)
				}
			} else if !errors.Is(err, ErrObjectIntegrity) || len(sources.Sources) != 0 {
				t.Errorf("Sources treated malformed regional authority as absent: %+v, %v", sources, err)
			}
		})
	}
}

func TestRefreshSourcesDoesNotCompareOrUseOtherBucketPairs(t *testing.T) {
	fake, objects := newObjectTestStore(t)
	root := t.TempDir()
	engine := strings.Repeat("a", 64)
	image := filepath.Join(t.TempDir(), "sources.json")
	t.Setenv("CODEGRAPH_BASES_IMAGE_LIST", image)
	lifecycleWrite(t, image, `{"revision":80,"sources":[],"buckets":{"test":"other-image-bucket"}}`)
	path := filepath.Join(root, "shared.json")
	oldConfig := `{"listRevision":90,"repositories":[],"buckets":{"test":"other-installed-bucket"}}`
	lifecycleWrite(t, path, oldConfig)
	c := Consumer{Root: root, Objects: objects, Buckets: BucketPair{"test": objectTestBucket}}
	order := []string{objectTestBucket}
	if _, err := c.refreshSources(t.Context(), engine, order); err == nil {
		t.Fatal("refresh during an outage accepted a list for another bucket pair")
	}
	if after, err := os.ReadFile(path); err != nil || string(after) != oldConfig {
		t.Fatalf("refresh without a matching list changed shared.json to %s: %v", after, err)
	}
	fake.put(SourcesObjectName, []byte(`{"revision":1,"sources":[]}`))
	got, err := c.refreshSources(t.Context(), engine, order)
	if err != nil || got.Revision != 1 {
		t.Fatalf("refresh = %+v, %v, want revision 1 from the matching pair", got, err)
	}
	config, err := readJSONFile[sharedConfig](path)
	if err != nil || config.ListRevision != 1 {
		t.Fatalf("installed configuration = %+v, %v, want revision 1", config, err)
	}
}

func TestRefreshSourcesUsesNewerMatchingImageListDuringOutage(t *testing.T) {
	_, objects := newObjectTestStore(t)
	var diagnostics bytes.Buffer
	consumer := Consumer{Root: t.TempDir(), Objects: objects, Buckets: BucketPair{"test": objectTestBucket}, Log: &diagnostics}
	engine := strings.Repeat("a", 64)
	path := filepath.Join(consumer.Root, "shared.json")
	lifecycleWrite(t, path, `{"listRevision":4,"repositories":[],"buckets":{"test":"example-bases"}}`)
	image := filepath.Join(t.TempDir(), "sources.json")
	t.Setenv("CODEGRAPH_BASES_IMAGE_LIST", image)
	lifecycleWrite(t, image, `{"revision":5,"sources":[{"repo":"github.com/example/widget","repositoryId":123456789,"defaultBranch":"main"}],"buckets":{"test":"example-bases"}}`)
	got, err := consumer.refreshSources(t.Context(), engine, []string{objectTestBucket})
	if err != nil || got.Revision != 5 || len(got.Sources) != 1 || got.Sources[0].RepositoryID != 123456789 {
		t.Fatalf("refresh during outage = %+v, %v, want the newer image list and success", got, err)
	}
	if log := diagnostics.String(); !strings.Contains(log, "read gs://example-bases/v1/sources.json") ||
		!strings.Contains(log, storage.ErrObjectNotExist.Error()) {
		t.Fatalf("refresh diagnostics = %q, want the remote read failure", log)
	}
	config, err := readJSONFile[sharedConfig](path)
	if err != nil || config.ListRevision != 5 || config.Buckets["test"] != objectTestBucket {
		t.Fatalf("installed configuration = %+v, %v, want the newer image revision with its bucket pair", config, err)
	}
}

func TestPrepareRejectsLocalBaseForPriorRepositoryIdentity(t *testing.T) {
	fake, objects := newObjectTestStore(t)
	checkout, rev := prepareContractCheckout(t)
	prepareContractGit(t, checkout, "remote", "add", "origin", "https://github.com/example/widget.git")
	engine := prepareContractIdentity(1000)
	c := prepareContractConsumer(t, objects)
	c.CodeGraph = lifecycleCLI(t, fmt.Sprintf(`if [ "$*" = "base engine-id" ]; then printf '%%s\n' '{"engine":%s,"hash":%q}'; else test "$*" = "base gc --repo github.com/example/widget"; fi`, engine.manifest, engine.index.Hash))
	t.Setenv("CODEGRAPH_BASES_IMAGE_LIST", filepath.Join(t.TempDir(), "absent.json"))
	fake.put(SourcesObjectName, []byte(`{"revision":5,"sources":[{"repo":"github.com/example/widget","repositoryId":123456790,"defaultBranch":"main"}]}`))

	for _, tc := range []struct {
		generation string
		identity   string
	}{
		{objectTestGeneration, `,"repositoryId":123456789`},
		{objectTestOtherGeneration, ""},
	} {
		dir := filepath.Join(c.Root, engine.index.Hash, objectTestRepo, "bases", tc.generation)
		lifecycleWrite(t, filepath.Join(dir, "manifest.json"), fmt.Sprintf(
			`{"repo":"github.com/example/widget"%s,"generation":%q,"commit":%q,"tree":%q,"engine":%s}`,
			tc.identity, tc.generation, rev.commit, rev.tree, engine.manifest))
		lifecycleWrite(t, filepath.Join(dir, "source-bucket"), objectTestBucket+"\n")
		lifecycleWrite(t, filepath.Join(dir, "lease"), "")
		if err := os.WriteFile(filepath.Join(dir, "codegraph.db"), []byte("old graph"), 0400); err != nil {
			t.Fatal(err)
		}
	}
	if result, err := c.Prepare(t.Context(), checkout); !errors.Is(err, ErrBaseMissing) {
		t.Fatalf("prepare selected a base from an old or missing identity: %+v, %v", result, err)
	}
	lifecycleExists(t, filepath.Join(c.Root, engine.index.Hash, objectTestRepo, "overlays"), false)
}

func prepareFixtureIndex(t *testing.T, fake *objectTestServer, fixture objectTestGenerationFixture, entry Entry) {
	t.Helper()
	entry.Run = "fixture"
	entry.RunSequence = 1
	entry.Created = time.Now().UTC()
	entry.Kind = "full"
	entry.PublishedAt = entry.Created
	fake.putJSON(objectTestIndexName(), Index{Engine: fixture.engine, Entries: []Entry{entry}})
}

func TestPrepareInstallsTheVersionNamedByTheIndex(t *testing.T) {
	fake, objects := newObjectTestStore(t)
	fixture := seedObjectTestGeneration(t, fake)
	prepareFixtureIndex(t, fake, fixture, fixture.entry)
	fake.put(fixture.entry.Database.Object, []byte("wrong live version"))
	fake.put(fixture.entry.Manifest.Object, []byte("different live manifest"))
	checkout := t.TempDir()
	initConsumerGitFixture(t, checkout)
	c := Consumer{Root: t.TempDir(), Objects: objects}
	result, err := c.prepareRepo(t.Context(), checkout, objectTestRepo, objectTestRepositoryID, fixture.engine.Hash, []string{objectTestBucket}, objectTestBucket)
	if err != nil {
		t.Fatal(err)
	}
	if result.Generation != fixture.entry.Generation || result.DownloadedBytes != fixture.entry.Database.Size {
		t.Fatalf("prepare returned %+v", result)
	}
	repoDir := filepath.Join(result.Store, objectTestRepo)
	baseDir := filepath.Join(repoDir, "bases", result.Generation)
	if got, err := os.ReadFile(filepath.Join(baseDir, "codegraph.db")); err != nil || !bytes.Equal(got, fixture.raw) {
		t.Fatalf("installed %q, expected named version: %v", got, err)
	}
	var registration struct{ Generation string }
	pins, err := filepath.Glob(filepath.Join(repoDir, "overlays", "*.json"))
	if err != nil || len(pins) != 1 {
		t.Fatalf("expected a single prepare registration, got %v: %v", pins, err)
	}
	body, err := os.ReadFile(pins[0])
	if err != nil || json.Unmarshal(body, &registration) != nil || registration.Generation != result.Generation {
		t.Fatalf("missing or wrong checkout registration: %s %v", body, err)
	}
}

func TestPrepareDistinguishesRemoteFailureFromAbsentBase(t *testing.T) {
	for _, phase := range []string{"usable", "missing index", "index read failure", "database read failure"} {
		t.Run(phase, func(t *testing.T) {
			fake, objects := newObjectTestStore(t)
			fixture := seedObjectTestGeneration(t, fake)
			if phase != "missing index" {
				prepareFixtureIndex(t, fake, fixture, fixture.entry)
			}
			const denial = "fixture read refused"
			var denials atomic.Int32
			fake.handleRequest = func(w http.ResponseWriter, req *http.Request) bool {
				if req.Method != http.MethodGet || req.URL.Query().Get("alt") != "media" {
					return false
				}
				if phase == "index read failure" && strings.HasSuffix(req.URL.Path, "/o/"+objectTestIndexName()) ||
					phase == "database read failure" && strings.HasSuffix(req.URL.Path, "/o/"+fixture.entry.Database.Object) {
					denials.Add(1)
					storageTestHTTPError(w, http.StatusForbidden, denial)
					return true
				}
				return false
			}
			checkout := t.TempDir()
			initConsumerGitFixture(t, checkout)
			c := Consumer{Root: t.TempDir(), Objects: objects}
			got, err := c.prepareRepo(t.Context(), checkout, objectTestRepo, objectTestRepositoryID, fixture.engine.Hash, []string{objectTestBucket}, objectTestBucket)
			switch phase {
			case "usable":
				if err != nil || got.Generation != fixture.entry.Generation {
					t.Errorf("Prepare with usable base = %+v, %v", got, err)
				}
			case "missing index":
				if !errors.Is(err, ErrBaseMissing) || got != (Prepared{}) {
					t.Errorf("Prepare with missing index = %+v, %v, want base-missing", got, err)
				}
			default:
				if denials.Load() == 0 {
					t.Fatal("fixture did not refuse the requested read")
				}
				if err == nil || errors.Is(err, ErrBaseMissing) || !strings.Contains(err.Error(), denial) || got != (Prepared{}) {
					t.Errorf("Prepare treated %s as base absence: %+v, %v", phase, got, err)
				}
			}
		})
	}
}

func TestPrepareDistinguishesManifestRangeRetry404FromFirstOpen404(t *testing.T) {
	testPrepareNamedMedia404(t, true)
}

func TestPrepareDistinguishesFinalSupplierIndex404FromFirstOpen404(t *testing.T) {
	for _, arm := range []string{"first_open_404", "healthy", "final_index_404"} {
		t.Run(arm, func(t *testing.T) {
			fake, objects := newObjectTestStore(t)
			checkout, rev := prepareContractCheckout(t)
			engine := prepareContractIdentity(1000)
			fixture := seedPrepareContractBase(t, fake, engine, 1, rev, []byte("supplier index recheck fixture"))
			c := prepareLateAbsenceConsumer(t, fake, objects, checkout, engine)
			indexName := prepareContractIndexName(engine.index.Hash)
			if arm != "first_open_404" {
				fake.putJSON(indexName, Index{Engine: engine.index, Entries: []Entry{fixture.entry}})
			}

			repoDir := prepareContractRepo(c, engine.index.Hash)
			stage := filepath.Join(repoDir, "staging", fixture.entry.Generation)
			indexPath := "/storage/v1/b/" + objectTestBucket + "/o/" + indexName
			indexRequest := storageTestRequest{kind: "media", name: indexName}
			databaseRequest := consumerAuditExactMedia(fixture.entry.Database)
			var finalReads atomic.Int32
			fake.handleRequest = func(w http.ResponseWriter, r *http.Request) bool {
				query := r.URL.Query()
				if r.Method != http.MethodGet || r.URL.Path != indexPath || query.Get("alt") != "media" {
					return false
				}
				if query.Has("generation") || r.Header.Get("Range") != "" {
					t.Errorf("supplier index request must open the live object: %s Range=%q", r.URL.RequestURI(), r.Header.Get("Range"))
					storageTestHTTPError(w, http.StatusBadRequest, "unexpected supplier index request")
					return true
				}
				history := fake.history()
				if !slices.Contains(history, databaseRequest) {
					return false
				}
				if _, err := os.Lstat(filepath.Join(repoDir, "bases", fixture.entry.Generation)); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("generation reached the base store before the final supplier index read: %v", err)
					storageTestHTTPError(w, http.StatusBadRequest, "generation already installed")
					return true
				}
				for name, want := range map[string][]byte{
					"manifest.json": fixture.manifest,
					"codegraph.db":  fixture.raw,
					"source-bucket": []byte(objectTestBucket + "\n"),
				} {
					if got, err := os.ReadFile(filepath.Join(stage, name)); err != nil || !bytes.Equal(got, want) {
						t.Errorf("final supplier index requested before staging completed: %s = %q, want %q, err=%v", name, got, want, err)
						storageTestHTTPError(w, http.StatusBadRequest, "generation not downloaded")
						return true
					}
				}
				finalReads.Add(1)
				if arm == "final_index_404" {
					storageTestHTTPError(w, http.StatusNotFound, "final supplying index disappeared")
					return true
				}
				return false
			}

			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			result, err := c.Prepare(ctx, checkout)
			history := fake.history()
			initial, download := slices.Index(history, indexRequest), slices.Index(history, databaseRequest)
			if initial < 0 {
				t.Fatalf("fixture missed the initial live supplier index request: %v", history)
			}
			switch arm {
			case "first_open_404":
				if download >= 0 || finalReads.Load() != 0 {
					t.Fatalf("initial supplier index 404 reached a download or final recheck: %v", history)
				}
				assertPrepareLateAbsenceNoInstall(t, repoDir, fixture.entry.Generation, result)
				if !errors.Is(err, ErrBaseMissing) || errors.Is(err, ErrObjectIntegrity) {
					t.Errorf("Prepare first-open supplier index 404 = %v, want base-missing", err)
				}
			case "healthy", "final_index_404":
				if download <= initial || finalReads.Load() != 1 {
					t.Fatalf("fixture missed the final supplier index read after offer and verified download: final reads=%d, history=%v", finalReads.Load(), history)
				}
				if arm == "healthy" {
					assertPrepareLateAbsenceInstall(t, c.Root, checkout, fixture, result, err)
					return
				}
				assertPrepareLateAbsenceNoInstall(t, repoDir, fixture.entry.Generation, result)
				recheck := fmt.Sprintf("recheck withdrawal for %s from %s:", fixture.entry.Generation, objectTestBucket)
				indexURI := "gs://" + objectTestBucket + "/" + indexName
				if err == nil || errors.Is(err, ErrBaseMissing) || errors.Is(err, storage.ErrObjectNotExist) ||
					!strings.Contains(err.Error(), recheck) || !strings.Contains(err.Error(), indexURI) {
					t.Errorf("Prepare final supplier index 404 = %v, want uncertainty retaining %q and %s", err, recheck, indexURI)
				}
			}
		})
	}
}

func TestPrepareDistinguishesDatabaseRangeRetry404FromFirstOpen404(t *testing.T) {
	testPrepareNamedMedia404(t, false)
}

func testPrepareNamedMedia404(t *testing.T, estimateManifest bool) {
	t.Helper()
	for _, arm := range []string{"first_open_404", "healthy", "range_retry_404"} {
		t.Run(arm, func(t *testing.T) {
			fake, objects := newObjectTestStore(t)
			checkout, rev := prepareContractCheckout(t)
			if estimateManifest {
				rev.commit = objectTestCommit
			}
			engine := prepareContractIdentity(1000)
			fixture := seedPrepareContractBase(t, fake, engine, 1, rev, []byte("pinned media retry fixture"))
			c := prepareLateAbsenceConsumer(t, fake, objects, checkout, engine)
			offer := fixture.entry
			ref, body, action := &offer.Database, fixture.compressed, "download"
			if estimateManifest {
				ref, body, action = &offer.Manifest, fixture.manifest, "estimate"
			}
			if arm == "first_open_404" {
				ref.ObjectGeneration = 999
			}
			indexName := prepareContractIndexName(engine.index.Hash)
			fake.putJSON(indexName, Index{Engine: engine.index, Entries: []Entry{offer}})

			repoDir := prepareContractRepo(c, engine.index.Hash)
			stage := filepath.Join(repoDir, "staging", fixture.entry.Generation)
			mediaPath := "/storage/v1/b/" + objectTestBucket + "/o/" + ref.Object
			version := strconv.FormatInt(ref.ObjectGeneration, 10)
			partial := body[:len(body)/2]
			retryRange := fmt.Sprintf("bytes=%d-", len(partial))
			var opens, retries atomic.Int32
			fake.handleRequest = func(w http.ResponseWriter, r *http.Request) bool {
				query := r.URL.Query()
				if r.Method != http.MethodGet || r.URL.Path != mediaPath || query.Get("alt") != "media" {
					return false
				}
				span := r.Header.Get("Range")
				if query.Get("generation") != version || (span != "" && (arm != "range_retry_404" || span != retryRange || opens.Load() != 1)) {
					t.Errorf("pinned media request = generation %q Range %q, want generation %s and initial open or retry %q", query.Get("generation"), span, version, retryRange)
					storageTestHTTPError(w, http.StatusBadRequest, "unexpected pinned media request")
					return true
				}
				if span != "" {
					retries.Add(1)
					storageTestHTTPError(w, http.StatusNotFound, "interrupted pinned media disappeared")
					return true
				}
				if opens.Add(1) == 1 {
					if !slices.Contains(fake.history(), storageTestRequest{kind: "media", name: indexName}) {
						t.Error("pinned media requested before reading the live index offer")
						storageTestHTTPError(w, http.StatusBadRequest, "offer not read")
						return true
					}
					if estimateManifest {
						if _, err := os.Lstat(stage); !errors.Is(err, os.ErrNotExist) {
							t.Errorf("manifest estimation must open the object before staging: %s, err=%v", stage, err)
							storageTestHTTPError(w, http.StatusBadRequest, "manifest requested after staging began")
							return true
						}
					} else if got, err := os.ReadFile(filepath.Join(stage, "manifest.json")); err != nil || !bytes.Equal(got, fixture.manifest) {
						t.Errorf("database opened before staging the verified manifest: %q, err=%v", got, err)
						storageTestHTTPError(w, http.StatusBadRequest, "manifest not staged")
						return true
					}
				}
				if arm != "range_retry_404" {
					return false
				}
				w.Header().Set("X-Goog-Generation", version)
				w.Header().Set("Content-Length", strconv.FormatInt(ref.Size, 10))
				if n, err := w.Write(partial); err != nil || n != len(partial) {
					t.Errorf("partial pinned media response wrote %d of %d bytes: %v", n, len(partial), err)
				}
				if err := http.NewResponseController(w).Flush(); err != nil {
					t.Errorf("flush partial pinned media response: %v", err)
				}
				return true
			}

			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			result, err := c.Prepare(ctx, checkout)
			var wantRetries int32
			if arm == "range_retry_404" {
				wantRetries = 1
			}
			if opens.Load() == 0 || (arm != "healthy" && opens.Load() != 1) || retries.Load() != wantRetries {
				t.Fatalf("fixture missed the offer or pinned media exchange: history=%v, opens=%d, retries=%d, want retries=%d for %s generation %s Range %s\nPrepare = %+v, %v",
					fake.history(), opens.Load(), retries.Load(), wantRetries, ref.Object, version, retryRange, result, err)
			}
			if arm == "healthy" {
				assertPrepareLateAbsenceInstall(t, c.Root, checkout, fixture, result, err)
				return
			}
			assertPrepareLateAbsenceNoInstall(t, repoDir, fixture.entry.Generation, result)
			if estimateManifest && consumerAuditReadMedia(fake, fixture.entry.Database.Object) {
				t.Error("Prepare read the database after manifest estimation failed")
			}
			if arm == "first_open_404" {
				if !errors.Is(err, ErrBaseMissing) || errors.Is(err, ErrObjectIntegrity) {
					t.Errorf("Prepare first-open named media 404 for %s = %v, want base-missing", ref.Object, err)
				}
				return
			}
			failure := fmt.Sprintf("%s base %s from %s:", action, fixture.entry.Generation, objectTestBucket)
			if err == nil || errors.Is(err, ErrBaseMissing) || errors.Is(err, storage.ErrObjectNotExist) || !strings.Contains(err.Error(), failure) {
				t.Errorf("Prepare pinned media range retry 404 for %s = %v, want uncertainty retaining %q", ref.Object, err, failure)
			}
		})
	}
}

func prepareLateAbsenceConsumer(t *testing.T, fake *objectTestServer, objects Store, checkout string, engine prepareContractEngine) Consumer {
	t.Helper()
	prepareContractGit(t, checkout, "remote", "add", "origin", "https://github.com/example/widget.git")
	putConsumerAuditSources(fake, 1, objectTestRepositoryID)
	c := Consumer{
		Root: t.TempDir(), Objects: objects, Buckets: BucketPair{"fixture": objectTestBucket},
		CodeGraph: lifecycleCLI(t, fmt.Sprintf(`if [ "$*" = "base engine-id" ]; then printf '%%s\n' '{"engine":%s,"hash":%q}'; else test "$*" = "base gc --repo github.com/example/widget"; fi`, engine.manifest, engine.index.Hash)),
	}
	t.Setenv("CODEGRAPH_BASES_IMAGE_LIST", filepath.Join(c.Root, "absent-image-list.json"))
	return c
}

func assertPrepareLateAbsenceInstall(t *testing.T, root, checkout string, fixture objectTestGenerationFixture, result Prepared, err error) {
	t.Helper()
	if err != nil || result.Generation != fixture.entry.Generation ||
		result.Store != filepath.Join(root, fixture.engine.Hash) || result.DownloadedBytes != fixture.entry.Database.Size {
		t.Fatalf("Prepare healthy offer returned %+v, %v", result, err)
	}
	repoDir := filepath.Join(root, fixture.engine.Hash, objectTestRepo)
	assertPrepareContractBase(t, filepath.Join(repoDir, "bases", fixture.entry.Generation), fixture)
	assertPrepareContractRegistration(t, repoDir, checkout, fixture)
	assertPrepareContractNoStaging(t, repoDir)
}

func assertPrepareLateAbsenceNoInstall(t *testing.T, repoDir, generation string, result Prepared) {
	t.Helper()
	if result.Generation != "" || result.Store != "" || result.DownloadedBytes != 0 {
		t.Errorf("Prepare exposed a result after a failed read: %+v", result)
	}
	lifecycleExists(t, filepath.Join(repoDir, "bases", generation), false)
	lifecycleExists(t, filepath.Join(repoDir, "overlays"), false)
	lifecycleExists(t, filepath.Join(repoDir, "newest"), false)
	assertPrepareContractNoStaging(t, repoDir)
}

func TestPrepareRefusesLocalFallbackWithdrawnInTheOtherBucket(t *testing.T) {
	fake, objects := newObjectTestStore(t)
	fixture := seedObjectTestGeneration(t, fake)
	prepareFixtureIndex(t, fake, fixture, fixture.entry)
	const regionalBucket = "example-west"
	c := Consumer{
		Root: t.TempDir(), Objects: objects,
		Buckets: BucketPair{"us-west1": regionalBucket, "us-central1": objectTestBucket},
	}
	repoDir := filepath.Join(c.Root, fixture.engine.Hash, objectTestRepo)
	base := filepath.Join(repoDir, "bases", fixture.entry.Generation)
	if err := os.MkdirAll(base, 0700); err != nil {
		t.Fatal(err)
	}
	var regionalReads atomic.Int32
	fake.handleRequest = func(w http.ResponseWriter, r *http.Request) bool {
		if strings.HasSuffix(r.URL.Path, "/b/"+regionalBucket+"/o/"+objectTestIndexName()) {
			if regionalReads.Add(1) == 1 {
				writeMarksIndex(w, fixture.engine.Hash, fixture.entry.Generation)
			} else {
				storageTestHTTPError(w, http.StatusForbidden, "regional index became unavailable")
			}
			return true
		}
		return false
	}
	if _, err := objects.Download(t.Context(), objectTestBucket, objectTestRepo, objectTestRepositoryID, fixture.engine.Hash, fixture.entry, base); err != nil {
		t.Fatal(err)
	}
	checkout := t.TempDir()
	initConsumerGitFixture(t, checkout)
	result, err := c.prepareRepo(t.Context(), checkout, objectTestRepo, objectTestRepositoryID, fixture.engine.Hash, []string{regionalBucket, objectTestBucket}, regionalBucket)
	if err == nil || errors.Is(err, ErrBaseMissing) || !strings.Contains(err.Error(), "regional index became unavailable") || result.Generation != "" {
		t.Errorf("prepare returned generation %q with %v, want the regional failure and no generation after reading the withdrawal", result.Generation, err)
	}
	if got := regionalReads.Load(); got != 2 {
		t.Errorf("prepare made %d regional reads, want one withdrawal and one refusal", got)
	}
	lifecycleExists(t, filepath.Join(repoDir, "withdrawn", fixture.entry.Generation), true)
}

func TestPrepareRefusesOpaqueWithdrawalDirectory(t *testing.T) {
	for _, symlinked := range []bool{false, true} {
		t.Run(fmt.Sprint(symlinked), func(t *testing.T) {
			const configuredBucket = "example-bases-current"
			supplier, objects := newObjectTestStore(t)
			publicationTimestampBucket(t, supplier, configuredBucket)
			c := Consumer{Root: t.TempDir(), Objects: objects, Buckets: BucketPair{"fixture": configuredBucket}}
			checkout, rev := prepareContractCheckout(t)
			engine := prepareContractIdentity(1000)
			repoDir := prepareContractRepo(c, engine.index.Hash)
			writeNarrowAuditBase(t, repoDir, objectTestBucket, engine, rev, objectTestGeneration, time.Now().UTC())
			supplier.putJSON(prepareContractIndexName(engine.index.Hash), Index{
				Engine: engine.index, Withdrawn: []string{objectTestGeneration},
			})
			if symlinked {
				dir := filepath.Join(repoDir, "bases")
				if err := os.Rename(dir, dir+".original"); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(dir+".original", dir); err != nil {
					t.Fatal(err)
				}
			}
			result, err := c.prepareRepo(t.Context(), checkout, objectTestRepo, objectTestRepositoryID, engine.index.Hash, []string{configuredBucket}, configuredBucket)
			if symlinked {
				if err == nil || errors.Is(err, ErrBaseMissing) || !strings.Contains(err.Error(), "bases") || result != (Prepared{}) {
					t.Errorf("Prepare treated the opaque base directory as absent during withdrawal refresh: %+v, %v", result, err)
				}
			} else {
				if !errors.Is(err, ErrBaseMissing) || result != (Prepared{}) {
					t.Errorf("Prepare with a recorded supplier withdrawal = %+v, %v", result, err)
				}
				lifecycleExists(t, filepath.Join(repoDir, "withdrawn", objectTestGeneration), true)
			}
		})
	}
}

func TestPrepareDoesNotInstallWhenFinalIndexReadFailsDuringMarks(t *testing.T) {
	fake, objects := newObjectTestStore(t)
	fixture := seedObjectTestGeneration(t, fake)
	const otherRepo = "github.com/example/zz-other"
	c := Consumer{Root: t.TempDir(), Objects: objects}
	repoDir := filepath.Join(c.Root, fixture.engine.Hash, objectTestRepo)
	var manifest Manifest
	if err := json.Unmarshal(fixture.manifest, &manifest); err != nil {
		t.Fatal(err)
	}
	engine := prepareContractEngine{index: fixture.engine, manifest: manifest.Engine}
	marksInstalledBase(t, c.Root, engine, otherRepo, fixture.entry.Generation, objectTestBucket, objectTestRepositoryID+1)
	checkout := t.TempDir()

	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	downloadStarted, releaseDownload := make(chan struct{}), make(chan struct{})
	otherIndexStarted, releaseOtherIndex := make(chan struct{}), make(chan struct{})
	var finalIndexRead atomic.Bool
	fake.handleRequest = func(w http.ResponseWriter, r *http.Request) bool {
		switch {
		case strings.HasSuffix(r.URL.Path, "/o/"+fixture.entry.Database.Object):
			close(downloadStarted)
			select {
			case <-releaseDownload:
			case <-r.Context().Done():
			}
			return false
		case strings.HasSuffix(r.URL.Path, "/o/"+objectTestIndexName()):
			finalIndexRead.Store(true)
			storageTestHTTPError(w, http.StatusForbidden, "final supplying index read failed")
			return true
		case strings.HasSuffix(r.URL.Path, "/o/v1/github.com/example/zz-other/repositories/123456790/engines/"+fixture.engine.Hash+"/index.json"):
			close(otherIndexStarted)
			select {
			case <-releaseOtherIndex:
				writeMarksIndex(w, fixture.engine.Hash, lifecycleOtherGeneration)
			case <-r.Context().Done():
			}
			return true
		default:
			return false
		}
	}
	lock, err := lockRepo(ctx, c.Root, objectTestRepo)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	type outcome struct {
		result Prepared
		resume bool
		err    error
	}
	prepared := make(chan outcome, 1)
	go func() {
		best := candidate{id: fixture.entry.Generation, bucket: objectTestBucket, entry: fixture.entry}
		result, resume, err := c.tryRemote(ctx, checkout, objectTestRepo, objectTestRepositoryID, fixture.engine.Hash, objectTestBucket, best, candidate{}, lock)
		prepared <- outcome{result, resume, err}
	}()
	select {
	case <-downloadStarted:
	case got := <-prepared:
		t.Fatalf("prepare exited before starting the download: %+v", got)
	case <-ctx.Done():
		t.Fatal("prepare did not start the download")
	}
	marked := make(chan error, 1)
	go func() { marked <- c.Marks(ctx) }()
	select {
	case <-otherIndexStarted:
	case <-ctx.Done():
		t.Fatal("marks did not reach the other repository while the download was staged")
	}
	close(releaseDownload)
	var got outcome
	select {
	case got = <-prepared:
	case <-ctx.Done():
		t.Fatal("prepare did not attempt the final supplying index read")
	}
	close(releaseOtherIndex)
	if err := <-marked; err != nil {
		t.Fatal(err)
	}
	if !finalIndexRead.Load() {
		t.Fatal("fixture never refused the final supplying index read")
	}
	if clock := marksClock(t, c.Root, fixture.engine.Hash); clock["v1/github.com/example/zz-other/repositories/123456790"][objectTestBucket] == 0 {
		t.Fatal("the other repository did not advance its own clock")
	}
	if got.err == nil || !got.resume || !strings.Contains(got.err.Error(), "final supplying index read failed") {
		t.Errorf("prepare must try another candidate after the final index read fails: %+v", got)
	}
	lifecycleExists(t, filepath.Join(repoDir, "bases", fixture.entry.Generation), false)
	lifecycleExists(t, filepath.Join(repoDir, "staging", fixture.entry.Generation), false)
	lifecycleExists(t, filepath.Join(repoDir, "overlays"), false)
}

func TestPrepareRefusesIncompleteFinalSupplierIndex(t *testing.T) {
	for _, incomplete := range []bool{false, true} {
		t.Run(fmt.Sprintf("incomplete=%t", incomplete), func(t *testing.T) {
			fake, objects := newObjectTestStore(t)
			fixture := seedObjectTestGeneration(t, fake)
			prepareFixtureIndex(t, fake, fixture, fixture.entry)
			if incomplete {
				canonical := fake.objects[objectTestIndexName()][fake.live[objectTestIndexName()]]
				var index map[string]json.RawMessage
				if err := json.Unmarshal(canonical, &index); err != nil {
					t.Fatal(err)
				}
				var entries []json.RawMessage
				if err := json.Unmarshal(index["entries"], &entries); err != nil || len(entries) != 1 {
					t.Fatalf("fixture did not contain the offered row: %v", err)
				}
				var duplicate map[string]json.RawMessage
				if err := json.Unmarshal(entries[0], &duplicate); err != nil {
					t.Fatal(err)
				}
				delete(duplicate, "withdrawn")
				malformed, err := json.Marshal(duplicate)
				if err != nil {
					t.Fatal(err)
				}
				index["entries"], err = json.Marshal(append(entries, malformed))
				if err != nil {
					t.Fatal(err)
				}
				fake.putJSON(objectTestIndexName(), index)
			}
			c := Consumer{Root: t.TempDir(), Objects: objects}
			lock, err := lockRepo(t.Context(), c.Root, objectTestRepo)
			if err != nil {
				t.Fatal(err)
			}
			defer lock.Close()
			best := candidate{id: fixture.entry.Generation, bucket: objectTestBucket, entry: fixture.entry}
			got, retry, err := c.tryRemote(t.Context(), t.TempDir(), objectTestRepo, objectTestRepositoryID, fixture.engine.Hash, objectTestBucket, best, candidate{}, lock)
			dbRead := slices.Index(fake.history(), consumerAuditExactMedia(fixture.entry.Database))
			if dbRead < 0 || !slices.Contains(fake.history()[dbRead+1:], storageTestRequest{kind: "media", name: objectTestIndexName()}) {
				t.Fatal("fixture missed the downloaded entry's final index read")
			}
			if incomplete {
				if got != (Prepared{}) || !retry || !errors.Is(err, ErrObjectIntegrity) {
					t.Errorf("Prepare installed from an incomplete final supplier index: %+v, retry=%t, err=%v", got, retry, err)
				}
			} else if err != nil || retry || got.Generation != fixture.entry.Generation {
				t.Errorf("complete supplier index did not install: %+v, retry=%t, err=%v", got, retry, err)
			}
			repoDir := filepath.Join(c.Root, fixture.engine.Hash, objectTestRepo)
			lifecycleExists(t, filepath.Join(repoDir, "bases", fixture.entry.Generation), !incomplete)
		})
	}
}

func TestPrepareDoesNotInstallWhenSelectedGenerationIsNoLongerReadable(t *testing.T) {
	fake, objects := newObjectTestStore(t)
	fixture := seedObjectTestGeneration(t, fake)
	damaged := fixture.entry
	damaged.Generation = "../outside-staging"
	prepareFixtureIndex(t, fake, fixture, damaged)

	c := Consumer{Root: t.TempDir(), Objects: objects}
	lock, err := lockRepo(t.Context(), c.Root, objectTestRepo)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	best := candidate{id: fixture.entry.Generation, bucket: objectTestBucket, entry: fixture.entry}
	result, resume, err := c.tryRemote(t.Context(), t.TempDir(), objectTestRepo, objectTestRepositoryID, fixture.engine.Hash, objectTestBucket, best, candidate{}, lock)
	if !resume || !errors.Is(err, ErrObjectIntegrity) {
		t.Fatalf("prepare tried an entry that became invalid: %+v, resume=%t, %v", result, resume, err)
	}
	repoDir := filepath.Join(c.Root, fixture.engine.Hash, objectTestRepo)
	lifecycleExists(t, filepath.Join(repoDir, "bases", fixture.entry.Generation), false)
	assertPrepareContractNoStaging(t, repoDir)
}

func TestFetchLeavesNoGenerationOrStageOnIntegrityError(t *testing.T) {
	for _, kind := range []string{"compressed digest", "object version"} {
		t.Run(kind, func(t *testing.T) {
			fake, objects := newObjectTestStore(t)
			fixture := seedObjectTestGeneration(t, fake)
			entry := fixture.entry
			if kind == "compressed digest" {
				entry.Database.SHA256 = strings.Repeat("f", 64)
			} else {
				fake.mediaGeneration[entry.Database.Object] = entry.Database.ObjectGeneration + 1
			}
			prepareFixtureIndex(t, fake, fixture, entry)
			fake.put(SourcesObjectName, []byte(`{"revision":1,"sources":[{"repo":"github.com/example/widget","repositoryId":123456789,"defaultBranch":"main"}]}`))
			c := Consumer{Root: t.TempDir(), Objects: objects, Buckets: BucketPair{"example": objectTestBucket}}
			if _, err := c.Fetch(t.Context(), objectTestRepo, fixture.engine.Hash, entry.Generation); err == nil {
				t.Fatal("unverified test generation was accepted")
			}
			repoDir := filepath.Join(c.Root, fixture.engine.Hash, objectTestRepo)
			for _, path := range []string{"bases", "staging"} {
				items, err := listDirs(filepath.Join(repoDir, path))
				if (err != nil && !errors.Is(err, os.ErrNotExist)) || len(items.names) != 0 || len(items.skipped) != 0 {
					t.Fatalf("%s contains %+v: %v", path, items, err)
				}
			}
			for _, request := range fake.history() {
				if request.kind == "media" && request.name == entry.Database.Object {
					return
				}
			}
			t.Fatal("test never reached the corrupt database object")
		})
	}
}

func TestPrepareReportsDiskLowBeforeStartingTheDownload(t *testing.T) {
	fake, objects := newObjectTestStore(t)
	fixture := seedObjectTestGeneration(t, fake)
	// Use the largest valid object size so the control also exceeds gVisor's synthetic tmpfs capacity.
	fixture.entry.Raw.Size = math.MaxInt64 - 1
	prepareFixtureIndex(t, fake, fixture, fixture.entry)
	checkout := t.TempDir()
	initConsumerGitFixture(t, checkout)
	c := Consumer{Root: t.TempDir(), Objects: objects}
	_, err := c.prepareRepo(t.Context(), checkout, objectTestRepo, objectTestRepositoryID, fixture.engine.Hash, []string{objectTestBucket}, objectTestBucket)
	if !errors.Is(err, ErrDiskLow) {
		t.Fatalf("prepare returned %v, want disk-low", err)
	}
	for _, request := range fake.history() {
		if request.name == fixture.entry.Database.Object {
			t.Fatalf("prepare fetched the database with insufficient disk: %+v", request)
		}
	}
}

func TestSecondRecoveryWaitsAndReusesInstalledBase(t *testing.T) {
	fake, objects := newObjectTestStore(t)
	fixture := seedObjectTestGeneration(t, fake)
	c := Consumer{Root: t.TempDir(), Objects: objects}
	repoDir := filepath.Join(c.Root, fixture.engine.Hash, objectTestRepo)
	first, err := reserve(repoDir, fixture.entry, true)
	if err != nil {
		t.Fatal(err)
	}
	defer first.close()
	second, err := lockRepo(t.Context(), c.Root, objectTestRepo)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	type outcome struct {
		result Prepared
		err    error
	}
	finished := make(chan outcome, 1)
	checkout := t.TempDir()
	go func() {
		entry := fixture.entry
		entry.Generation = objectTestOtherGeneration
		other := candidate{id: entry.Generation, bucket: objectTestBucket, entry: entry}
		result, _, err := c.tryRemote(ctx, checkout, objectTestRepo, objectTestRepositoryID, fixture.engine.Hash, objectTestBucket, other, candidate{}, second)
		finished <- outcome{result, err}
	}()
	installationLock, err := lockRepo(ctx, c.Root, objectTestRepo)
	if err != nil {
		t.Fatalf("the waiting prepare held the repository lock: %v", err)
	}
	if got := fake.history(); len(got) != 0 {
		t.Errorf("the second prepare started storage traffic while the first held a reservation: %v", got)
	}
	if _, err := objects.Download(ctx, objectTestBucket, objectTestRepo, objectTestRepositoryID, fixture.engine.Hash, fixture.entry, first.dir); err != nil {
		installationLock.Close()
		t.Fatal(err)
	}
	if err := install(repoDir, fixture.entry, first.dir); err != nil {
		installationLock.Close()
		t.Fatal(err)
	}
	first.close()
	installationLock.Close()
	select {
	case got := <-finished:
		if got.err != nil || got.result.Generation != fixture.entry.Generation || got.result.DownloadedBytes != 0 {
			t.Fatalf("waiting prepare returned %+v", got)
		}
	case <-ctx.Done():
		t.Fatal("waiting prepare did not complete after install")
	}
}
