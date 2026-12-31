package codegraphbases

import (
	"bytes"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
)

const (
	partialIndexCentralBucket = "example-bases-central"
	partialIndexMirrorBucket  = "example-bases-mirror"
	partialIndexOtherEngine   = "ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff"
)

type partialIndexKind struct {
	name string
	body []byte
	cut  int
}

func partialIndexKinds(engine string, repositoryID int64, generation string) []partialIndexKind {
	head := fmt.Sprintf(`"engine":{"hash":%q,"release":"v1.0.0","settings":{}}`, engine)
	withdrawn := fmt.Sprintf(`"withdrawn":[%q]`, generation)
	whole := fmt.Sprintf(`{%s,%s,"entries":[],"retired":[]}`, head, withdrawn)
	return []partialIndexKind{
		{name: "truncated_body", body: []byte(whole), cut: strings.Index(whole, `"entries"`) + 4},
		{name: "size_limit", body: fmt.Appendf(nil, `{%s,%s,"entries":[],"retired":[],"padding":"%s"}`, head, withdrawn, strings.Repeat("x", maxObjectJSON))},
		{name: "decode_failure", body: fmt.Appendf(nil, `{"engine":{"hash":%q,"release":12,"settings":{}},"entries":[],%s,"retired":[]}`, engine, withdrawn)},
		{name: "missing_member", body: fmt.Appendf(nil, `{%s,"entries":[{"repositoryId":%d,"generation":%q,"withdrawn":true}],"withdrawn":[]}`, head, repositoryID, generation)},
		{name: "engine_hash_mismatch", body: fmt.Appendf(nil, `{"engine":{"hash":%q,"release":"v1.0.0","settings":{}},"entries":[],%s,"retired":[]}`, partialIndexOtherEngine, withdrawn)},
		{name: "invalid_retirement", body: fmt.Appendf(nil, `{%s,"entries":[],%s,"retired":[{"generation":"00000000-0000-4000-8000-000000000099","runSequence":0,"leftAt":"2026-01-01T00:00:00Z"}]}`, head, withdrawn)},
	}
}

func partialIndexKindNamed(t *testing.T, name, engine string, repositoryID int64, generation string) partialIndexKind {
	t.Helper()
	for _, kind := range partialIndexKinds(engine, repositoryID, generation) {
		if kind.name == name {
			return kind
		}
	}
	t.Fatalf("no partial index kind %q", name)
	return partialIndexKind{}
}

func partialIndexMismatched(name, members string) partialIndexKind {
	return partialIndexKind{name: name, body: fmt.Appendf(nil, `{"engine":{"hash":%q,"release":"v1.0.0","settings":{}},%s}`, partialIndexOtherEngine, members)}
}

func servePartialIndex(w http.ResponseWriter, r *http.Request, kind partialIndexKind) {
	if r.URL.Query().Get("generation") != "" {
		storageTestHTTPError(w, http.StatusForbidden, "fixture refuses the resumed index read")
		return
	}
	sent := kind.body
	if kind.cut > 0 {
		sent = sent[:kind.cut]
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Goog-Generation", "7")
	w.Header().Set("Content-Length", strconv.Itoa(len(kind.body)))
	_, _ = w.Write(sent)
	_ = http.NewResponseController(w).Flush()
}

func partialIndexLine(bucket, object string) string {
	return "index-partial: gs://" + bucket + "/" + object
}

func partialIndexRecord(generation, bucket, object string) string {
	return "recorded withdrawal of generation " + generation + " listed by gs://" + bucket + "/" + object
}

func assertPartialIndexLog(t *testing.T, log string, typed []string, records ...string) {
	t.Helper()
	lines := strings.Split(log, "\n")
	count := func(want string) int {
		n := 0
		for _, line := range lines {
			if line == want {
				n++
			}
		}
		return n
	}
	for _, want := range typed {
		if got := count(want); got != 1 {
			t.Errorf("log holds %d lines %q, want 1; log:\n%s", got, want, log)
		}
	}
	for _, line := range lines {
		if strings.Contains(line, "index-partial") && !slices.Contains(typed, line) {
			t.Errorf("log line %q is not exactly an expected typed reason; log:\n%s", line, log)
		}
	}
	for _, want := range records {
		if got := count(want); got != 1 {
			t.Errorf("log holds %d record lines %q, want 1; log:\n%s", got, want, log)
		}
	}
}

func assertPartialIndexTombstones(t *testing.T, repoDir, generation string, want bool) {
	t.Helper()
	for _, path := range []string{
		filepath.Join(repoDir, "withdrawn", "by-repository", "123456789", generation),
		filepath.Join(repoDir, "withdrawn", generation),
	} {
		info, err := os.Lstat(path)
		switch {
		case !want && !errors.Is(err, os.ErrNotExist):
			t.Errorf("tombstone %s exists (stat: %v), want none", path, err)
		case want && err != nil:
			t.Errorf("missing tombstone %s: %v", path, err)
		case want && (!info.Mode().IsRegular() || info.Size() != 0):
			t.Errorf("tombstone %s is %v with %d bytes, want an empty regular file", path, info.Mode(), info.Size())
		}
	}
}

func partialIndexCentral(t *testing.T, fake *objectTestServer, index func(http.ResponseWriter, *http.Request)) *objectTestServer {
	t.Helper()
	central := publicationTimestampBucket(t, fake, partialIndexCentralBucket)
	putConsumerAuditSources(central, 1, objectTestRepositoryID)
	route := fake.handleRequest
	path := "/storage/v1/b/" + partialIndexCentralBucket + "/o/" + objectTestIndexName()
	fake.handleRequest = func(w http.ResponseWriter, r *http.Request) bool {
		if index != nil && r.Method == http.MethodGet && r.URL.Path == path && r.URL.Query().Get("alt") == "media" {
			index(w, r)
			return true
		}
		return route(w, r)
	}
	return central
}

func partialIndexSwapOnDownload(fake *objectTestServer, entry Entry, swap func()) {
	route := fake.handleRequest
	path := "/storage/v1/b/" + objectTestBucket + "/o/" + entry.Database.Object
	var swapped atomic.Bool
	fake.handleRequest = func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method == http.MethodGet && r.URL.Path == path && r.URL.Query().Get("alt") == "media" && swapped.CompareAndSwap(false, true) {
			swap()
		}
		return route != nil && route(w, r)
	}
}

type partialIndexPrepareFixture struct {
	fake    *objectTestServer
	central *objectTestServer
	fixture objectTestGenerationFixture
	c       Consumer
	log     *bytes.Buffer
	repoDir string
}

func newPartialIndexPrepare(t *testing.T, centralIndex func(http.ResponseWriter, *http.Request)) partialIndexPrepareFixture {
	t.Helper()
	fake, objects := newObjectTestStore(t)
	fixture := seedObjectTestGeneration(t, fake)
	prepareFixtureIndex(t, fake, fixture, fixture.entry)
	central := partialIndexCentral(t, fake, centralIndex)
	log := new(bytes.Buffer)
	c := Consumer{
		Root: t.TempDir(), Objects: objects, Log: log,
		CodeGraph: lifecycleCLI(t, `test "$*" = "base gc --repo github.com/example/widget"`),
	}
	return partialIndexPrepareFixture{
		fake: fake, central: central, fixture: fixture, c: c, log: log,
		repoDir: filepath.Join(c.Root, fixture.engine.Hash, objectTestRepo),
	}
}

func (f partialIndexPrepareFixture) prepare(t *testing.T, order ...string) (Prepared, error) {
	t.Helper()
	checkout := t.TempDir()
	initConsumerGitFixture(t, checkout)
	return f.c.prepareRepo(t.Context(), checkout, objectTestRepo, objectTestRepositoryID, f.fixture.engine.Hash, order, objectTestBucket)
}

type partialIndexFetchFixture struct {
	fake    *objectTestServer
	fixture objectTestGenerationFixture
	c       Consumer
	log     *bytes.Buffer
	repoDir string
}

func newPartialIndexFetch(t *testing.T) partialIndexFetchFixture {
	t.Helper()
	fake, objects := newObjectTestStore(t)
	fixture := seedObjectTestGeneration(t, fake)
	putConsumerAuditSources(fake, 1, objectTestRepositoryID)
	prepareFixtureIndex(t, fake, fixture, fixture.entry)
	log := new(bytes.Buffer)
	c := Consumer{Root: t.TempDir(), Objects: objects, Buckets: BucketPair{"fixture": objectTestBucket}, Log: log}
	return partialIndexFetchFixture{
		fake: fake, fixture: fixture, c: c, log: log,
		repoDir: filepath.Join(c.Root, fixture.engine.Hash, objectTestRepo),
	}
}

func (f partialIndexFetchFixture) fetch(t *testing.T) (Prepared, error) {
	t.Helper()
	return f.c.Fetch(t.Context(), objectTestRepo, f.fixture.engine.Hash, f.fixture.entry.Generation)
}

func (f partialIndexFetchFixture) installFromSupplier(t *testing.T) {
	t.Helper()
	mirror := publicationTimestampBucket(t, f.fake, partialIndexMirrorBucket)
	putConsumerAuditSources(mirror, 1, objectTestRepositoryID)
	prepareFixtureIndex(t, mirror, f.fixture, f.fixture.entry)
	if result, err := f.fetch(t); err != nil || result.Generation != f.fixture.entry.Generation {
		t.Fatalf("Fetch from the supplier = %+v, %v, want generation %s installed", result, err, f.fixture.entry.Generation)
	}
	assertPrepareContractBase(t, filepath.Join(f.repoDir, "bases", f.fixture.entry.Generation), f.fixture)
}

// TestPartialIndexPrepareHonoursSalvagedWithdrawal fails if Store.readIndex drops
// the withdrawals of an index whose read failed after the object answered, or if
// prepareRepo skips them, because prepare then installs from west the generation
// that central's partly read index withdraws.
func TestPartialIndexPrepareHonoursSalvagedWithdrawal(t *testing.T) {
	for _, kind := range partialIndexKinds(objectTestEngineHash, objectTestRepositoryID, objectTestGeneration) {
		t.Run(kind.name, func(t *testing.T) {
			f := newPartialIndexPrepare(t, func(w http.ResponseWriter, r *http.Request) { servePartialIndex(w, r, kind) })
			result, err := f.prepare(t, objectTestBucket, partialIndexCentralBucket)
			if result.Generation != "" {
				t.Fatalf("prepare installed %s from west although central's partly read index withdraws it: %+v, %v", result.Generation, result, err)
			}
			lifecycleExists(t, filepath.Join(f.repoDir, "bases", objectTestGeneration), false)
			assertPartialIndexTombstones(t, f.repoDir, objectTestGeneration, true)
			typed := partialIndexLine(partialIndexCentralBucket, objectTestIndexName())
			if err == nil || !strings.Contains(err.Error(), typed) {
				t.Errorf("failed prepare returned %v, want the typed reason %q", err, typed)
			}
			assertPartialIndexLog(t, f.log.String(), []string{typed}, partialIndexRecord(objectTestGeneration, partialIndexCentralBucket, objectTestIndexName()))
		})
	}
}

// TestPartialIndexPrepareReportsTypedReason fails if a partial read stops prepare
// from offering a generation that no salvaged entry withdraws, if the typed reason
// is dropped when a base installs, or if a failed prepare loses the reason or the
// class or text of its cause.
func TestPartialIndexPrepareReportsTypedReason(t *testing.T) {
	typed := partialIndexLine(partialIndexCentralBucket, objectTestIndexName())
	for _, leaf := range []string{"installs_unwithdrawn_generation", "logs_typed_reason", "failed_prepare_returns_typed_reason", "failed_prepare_keeps_cause_class", "failed_prepare_keeps_cause_text"} {
		t.Run(leaf, func(t *testing.T) {
			kind := partialIndexKindNamed(t, "engine_hash_mismatch", objectTestEngineHash, objectTestRepositoryID, objectTestOtherGeneration)
			f := newPartialIndexPrepare(t, func(w http.ResponseWriter, r *http.Request) { servePartialIndex(w, r, kind) })
			if strings.HasPrefix(leaf, "failed_prepare") {
				f.fake.putJSON(objectTestIndexName(), Index{Engine: f.fixture.engine})
			}
			result, err := f.prepare(t, objectTestBucket, partialIndexCentralBucket)
			switch leaf {
			case "installs_unwithdrawn_generation":
				if err != nil || result.Generation != objectTestGeneration {
					t.Fatalf("prepare after a partial read of central = %+v, %v, want west's unwithdrawn generation %s", result, err, objectTestGeneration)
				}
				assertPartialIndexTombstones(t, f.repoDir, objectTestGeneration, false)
			case "logs_typed_reason":
				if err != nil || result.Generation != objectTestGeneration {
					t.Fatalf("prepare after a partial read of central = %+v, %v, want west's unwithdrawn generation %s", result, err, objectTestGeneration)
				}
				assertPartialIndexLog(t, f.log.String(), []string{typed})
			case "failed_prepare_returns_typed_reason":
				if result.Generation != "" || err == nil || !strings.Contains(err.Error(), typed) {
					t.Errorf("failed prepare = %+v, %v, want an error holding %q", result, err, typed)
				}
			case "failed_prepare_keeps_cause_class":
				if result.Generation != "" || !errors.Is(err, ErrObjectIntegrity) || errors.Is(err, ErrBaseMissing) {
					t.Errorf("failed prepare = %+v, %v, want the index's integrity failure and not base-missing", result, err)
				}
			case "failed_prepare_keeps_cause_text":
				_, _, _, cause := f.c.Objects.readIndex(t.Context(), partialIndexCentralBucket, objectTestRepo, objectTestRepositoryID, f.fixture.engine.Hash, indexAdministrative, "")
				if result.Generation != "" || cause == nil || err == nil || !strings.Contains(err.Error(), cause.Error()) {
					t.Errorf("failed prepare = %+v, %v, want an error holding the index read failure %v", result, err, cause)
				}
			}
		})
	}
}

// TestPartialIndexPrepareIgnoresUnparsedWithdrawals fails if the salvage honours a
// withdrawal element that does not parse on its own: a non-string member of the
// top-level withdrawn array, an entry for another repository or without a true
// withdrawn flag, or a withdrawn member that is nested or misspelled.
func TestPartialIndexPrepareIgnoresUnparsedWithdrawals(t *testing.T) {
	g := strconv.Quote(objectTestGeneration)
	for _, kind := range []partialIndexKind{
		partialIndexMismatched("withdrawn_element_not_a_string", `"entries":[],"withdrawn":[12345,{"generation":`+g+`},[`+g+`],null],"retired":[]`),
		partialIndexMismatched("entry_for_another_repository", fmt.Sprintf(`"entries":[{"repositoryId":%d,"generation":%s,"withdrawn":true}],"withdrawn":[],"retired":[]`, objectTestRepositoryID+1, g)),
		partialIndexMismatched("entry_withdrawn_not_true", fmt.Sprintf(`"entries":[{"repositoryId":%d,"generation":%s,"withdrawn":"true"}],"withdrawn":[],"retired":[]`, objectTestRepositoryID, g)),
		partialIndexMismatched("misspelled_member", `"entries":[],"Withdrawn":[`+g+`],"withdrawn":[],"retired":[]`),
		{name: "nested_withdrawn_member", body: fmt.Appendf(nil, `{"engine":{"hash":%q,"release":"v1.0.0","settings":{},"withdrawn":[%s]},"entries":[],"withdrawn":[],"retired":[]}`, partialIndexOtherEngine, g)},
	} {
		t.Run(kind.name, func(t *testing.T) {
			f := newPartialIndexPrepare(t, func(w http.ResponseWriter, r *http.Request) { servePartialIndex(w, r, kind) })
			result, err := f.prepare(t, objectTestBucket, partialIndexCentralBucket)
			if err != nil || result.Generation != objectTestGeneration {
				t.Fatalf("prepare = %+v, %v, want west's generation %s installed despite an unparsed withdrawal", result, err, objectTestGeneration)
			}
			assertPartialIndexTombstones(t, f.repoDir, objectTestGeneration, false)
		})
	}
}

// TestPartialIndexCompleteReadUnchanged fails if a complete index read is treated
// as partial (a typed reason is logged) or loses its withdrawal effect.
func TestPartialIndexCompleteReadUnchanged(t *testing.T) {
	for _, listed := range []bool{true, false} {
		name := "not_listed"
		if listed {
			name = "withdrawn_listed"
		}
		t.Run(name, func(t *testing.T) {
			f := newPartialIndexPrepare(t, nil)
			index := Index{Engine: f.fixture.engine}
			if listed {
				index.Withdrawn = []string{objectTestGeneration}
			}
			f.central.putJSON(objectTestIndexName(), index)
			result, err := f.prepare(t, objectTestBucket, partialIndexCentralBucket)
			if listed {
				if result.Generation != "" || !errors.Is(err, ErrBaseMissing) {
					t.Errorf("prepare = %+v, %v, want base-missing for a generation central withdraws", result, err)
				}
			} else if err != nil || result.Generation != objectTestGeneration {
				t.Errorf("prepare = %+v, %v, want west's generation %s", result, err, objectTestGeneration)
			}
			assertPartialIndexTombstones(t, f.repoDir, objectTestGeneration, listed)
			if strings.Contains(f.log.String(), "index-partial") {
				t.Errorf("complete reads logged a partial read:\n%s", f.log.String())
			}
		})
	}
}

// TestPartialIndexMarksHonoursSalvagedWithdrawal fails if readRepoMarks skips the
// withdrawals of a partly read index, does not log its typed reason, or if the
// record line does not name the index that listed the withdrawal; its control
// fails if marks honours an entry for another repository.
func TestPartialIndexMarksHonoursSalvagedWithdrawal(t *testing.T) {
	identity := prepareContractIdentity(1000)
	engine := identity.index.Hash
	indexObject := "v1/forge.example/team/project/repositories/123456789/engines/" + engine + "/index.json"
	cases := []struct {
		kind partialIndexKind
		want bool
	}{
		{partialIndexKindNamed(t, "truncated_body", engine, objectTestRepositoryID, lifecycleGeneration), true},
		{partialIndexKindNamed(t, "missing_member", engine, objectTestRepositoryID, lifecycleGeneration), true},
		{partialIndexKind{name: "entry_for_another_repository", body: fmt.Appendf(nil,
			`{"engine":{"hash":%q,"release":"v1.0.0","settings":{}},"entries":[{"repositoryId":%d,"generation":%q,"withdrawn":true}],"withdrawn":[]}`,
			engine, objectTestRepositoryID+1, lifecycleGeneration)}, false},
	}
	for _, tc := range cases {
		t.Run(tc.kind.name, func(t *testing.T) {
			root := t.TempDir()
			repoDir := filepath.Join(root, engine, lifecycleRepo)
			marksInstalledBase(t, root, identity, lifecycleRepo, lifecycleGeneration, "fixture-west", objectTestRepositoryID)
			marksInstalledBase(t, root, identity, lifecycleRepo, lifecycleOtherGeneration, "fixture-central", objectTestRepositoryID)
			client := marksFixture(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/storage/v1/b/fixture-west/o/" + indexObject:
					writeMarksWithdrawals(w, engine, nil)
				case "/storage/v1/b/fixture-central/o/" + indexObject:
					servePartialIndex(w, r, tc.kind)
				default:
					t.Errorf("unexpected request %s", r.URL.Path)
					http.NotFound(w, r)
				}
			})
			var log bytes.Buffer
			c := Consumer{Root: root, Objects: Store{Client: client}, Log: &log}
			if err := c.Marks(t.Context()); err != nil {
				t.Errorf("marks returned %v", err)
			}
			lifecycleExists(t, filepath.Join(repoDir, "bases", lifecycleGeneration, "withdrawn"), tc.want)
			assertPartialIndexTombstones(t, repoDir, lifecycleGeneration, tc.want)
			lifecycleExists(t, filepath.Join(repoDir, "bases", lifecycleOtherGeneration, "withdrawn"), false)
			assertPartialIndexTombstones(t, repoDir, lifecycleOtherGeneration, false)
			if tc.want {
				assertPartialIndexLog(t, log.String(), []string{partialIndexLine("fixture-central", indexObject)}, partialIndexRecord(lifecycleGeneration, "fixture-central", indexObject))
			}
		})
	}
}

// TestPartialIndexRecordNamesListingIndex fails if a writer that creates the
// repository-scoped tombstone first (prepare's selection, prepare's download
// recheck, Fetch's index read, Fetch's download recheck or the installed supplier
// check) logs no record line naming the index that listed the withdrawal.
func TestPartialIndexRecordNamesListingIndex(t *testing.T) {
	withdrawn := func(engine Engine) Index { return Index{Engine: engine, Withdrawn: []string{objectTestGeneration}} }
	t.Run("prepare_selection", func(t *testing.T) {
		f := newPartialIndexPrepare(t, nil)
		f.central.putJSON(objectTestIndexName(), withdrawn(f.fixture.engine))
		if result, err := f.prepare(t, objectTestBucket, partialIndexCentralBucket); result.Generation != "" || !errors.Is(err, ErrBaseMissing) {
			t.Fatalf("prepare = %+v, %v, want base-missing", result, err)
		}
		assertPartialIndexTombstones(t, f.repoDir, objectTestGeneration, true)
		assertPartialIndexLog(t, f.log.String(), nil, partialIndexRecord(objectTestGeneration, partialIndexCentralBucket, objectTestIndexName()))
	})
	t.Run("prepare_download_recheck", func(t *testing.T) {
		f := newPartialIndexPrepare(t, nil)
		partialIndexSwapOnDownload(f.fake, f.fixture.entry, func() { f.fake.putJSON(objectTestIndexName(), withdrawn(f.fixture.engine)) })
		if result, err := f.prepare(t, objectTestBucket); result.Generation != "" || err == nil {
			t.Fatalf("prepare = %+v, %v, want a refusal after the withdrawal during download", result, err)
		}
		lifecycleExists(t, filepath.Join(f.repoDir, "bases", objectTestGeneration), false)
		assertPartialIndexTombstones(t, f.repoDir, objectTestGeneration, true)
		assertPartialIndexLog(t, f.log.String(), nil, partialIndexRecord(objectTestGeneration, objectTestBucket, objectTestIndexName()))
	})
	t.Run("fetch_index", func(t *testing.T) {
		f := newPartialIndexFetch(t)
		f.fake.putJSON(objectTestIndexName(), withdrawn(f.fixture.engine))
		if result, err := f.fetch(t); result.Generation != "" || !errors.Is(err, ErrBaseMissing) {
			t.Fatalf("Fetch = %+v, %v, want base-missing", result, err)
		}
		assertPartialIndexTombstones(t, f.repoDir, objectTestGeneration, true)
		assertPartialIndexLog(t, f.log.String(), nil, partialIndexRecord(objectTestGeneration, objectTestBucket, objectTestIndexName()))
	})
	t.Run("fetch_download_recheck", func(t *testing.T) {
		f := newPartialIndexFetch(t)
		partialIndexSwapOnDownload(f.fake, f.fixture.entry, func() { f.fake.putJSON(objectTestIndexName(), withdrawn(f.fixture.engine)) })
		if result, err := f.fetch(t); result.Generation != "" || !errors.Is(err, ErrBaseMissing) {
			t.Fatalf("Fetch = %+v, %v, want base-missing after the withdrawal during download", result, err)
		}
		lifecycleExists(t, filepath.Join(f.repoDir, "bases", objectTestGeneration), false)
		assertPartialIndexTombstones(t, f.repoDir, objectTestGeneration, true)
		assertPartialIndexLog(t, f.log.String(), nil, partialIndexRecord(objectTestGeneration, objectTestBucket, objectTestIndexName()))
	})
	t.Run("fetch_installed_supplier", func(t *testing.T) {
		f := newPartialIndexFetch(t)
		f.installFromSupplier(t)
		f.fake.putJSON(objectTestIndexName(), withdrawn(f.fixture.engine))
		f.c.Buckets = BucketPair{"mirror": partialIndexMirrorBucket}
		if result, err := f.fetch(t); result.Generation != "" || !errors.Is(err, ErrBaseMissing) {
			t.Fatalf("Fetch from the mirror = %+v, %v, want base-missing from the installed supplier's withdrawal", result, err)
		}
		assertPartialIndexTombstones(t, f.repoDir, objectTestGeneration, true)
		assertPartialIndexLog(t, f.log.String(), nil, partialIndexRecord(objectTestGeneration, objectTestBucket, objectTestIndexName()))
	})
}

// TestPartialIndexRechecksHonourSalvagedWithdrawal fails if a single-index recheck
// (prepare's download recheck, Fetch's index read, Fetch's download recheck or the
// installed supplier check) refuses after a partial read without writing the
// tombstone for the withdrawal it read, or without logging the typed reason.
func TestPartialIndexRechecksHonourSalvagedWithdrawal(t *testing.T) {
	partial := func(t *testing.T) []byte {
		return partialIndexKindNamed(t, "engine_hash_mismatch", objectTestEngineHash, objectTestRepositoryID, objectTestGeneration).body
	}
	westLine := partialIndexLine(objectTestBucket, objectTestIndexName())
	t.Run("prepare_download_recheck", func(t *testing.T) {
		f := newPartialIndexPrepare(t, nil)
		body := partial(t)
		partialIndexSwapOnDownload(f.fake, f.fixture.entry, func() { f.fake.put(objectTestIndexName(), body) })
		if result, err := f.prepare(t, objectTestBucket); result.Generation != "" || err == nil {
			t.Fatalf("prepare = %+v, %v, want a refusal after the partial recheck", result, err)
		}
		lifecycleExists(t, filepath.Join(f.repoDir, "bases", objectTestGeneration), false)
		assertPartialIndexTombstones(t, f.repoDir, objectTestGeneration, true)
		assertPartialIndexLog(t, f.log.String(), []string{westLine}, partialIndexRecord(objectTestGeneration, objectTestBucket, objectTestIndexName()))
	})
	t.Run("fetch_index", func(t *testing.T) {
		useUnknownTestRegion(t)
		f := newPartialIndexFetch(t)
		kind := partialIndexKindNamed(t, "engine_hash_mismatch", objectTestEngineHash, objectTestRepositoryID, objectTestGeneration)
		partialIndexCentral(t, f.fake, func(w http.ResponseWriter, r *http.Request) { servePartialIndex(w, r, kind) })
		f.c.Buckets = BucketPair{"a-west": objectTestBucket, "b-central": partialIndexCentralBucket}
		if result, err := f.fetch(t); result.Generation != "" || err == nil {
			t.Fatalf("Fetch = %+v, %v, want a refusal after central's partial read", result, err)
		}
		assertPartialIndexTombstones(t, f.repoDir, objectTestGeneration, true)
		assertPartialIndexLog(t, f.log.String(), []string{partialIndexLine(partialIndexCentralBucket, objectTestIndexName())}, partialIndexRecord(objectTestGeneration, partialIndexCentralBucket, objectTestIndexName()))
		f.c.Buckets = BucketPair{"a-west": objectTestBucket}
		if result, err := f.fetch(t); result.Generation != "" || !errors.Is(err, ErrBaseMissing) {
			t.Errorf("Fetch from west alone after central's partial read = %+v, %v, want base-missing", result, err)
		}
		lifecycleExists(t, filepath.Join(f.repoDir, "bases", objectTestGeneration), false)
	})
	t.Run("fetch_download_recheck", func(t *testing.T) {
		f := newPartialIndexFetch(t)
		body := partial(t)
		partialIndexSwapOnDownload(f.fake, f.fixture.entry, func() { f.fake.put(objectTestIndexName(), body) })
		if result, err := f.fetch(t); result.Generation != "" || err == nil {
			t.Fatalf("Fetch = %+v, %v, want a refusal after the partial recheck", result, err)
		}
		lifecycleExists(t, filepath.Join(f.repoDir, "bases", objectTestGeneration), false)
		assertPartialIndexTombstones(t, f.repoDir, objectTestGeneration, true)
		assertPartialIndexLog(t, f.log.String(), []string{westLine}, partialIndexRecord(objectTestGeneration, objectTestBucket, objectTestIndexName()))
	})
	t.Run("fetch_installed_supplier", func(t *testing.T) {
		f := newPartialIndexFetch(t)
		f.installFromSupplier(t)
		f.fake.put(objectTestIndexName(), partial(t))
		f.c.Buckets = BucketPair{"mirror": partialIndexMirrorBucket}
		if result, err := f.fetch(t); result.Generation != "" || err == nil {
			t.Fatalf("Fetch from the mirror = %+v, %v, want a refusal after the installed supplier's partial read", result, err)
		}
		lifecycleExists(t, filepath.Join(f.repoDir, "bases", objectTestGeneration, "withdrawn"), true)
		assertPartialIndexTombstones(t, f.repoDir, objectTestGeneration, true)
		assertPartialIndexLog(t, f.log.String(), []string{westLine}, partialIndexRecord(objectTestGeneration, objectTestBucket, objectTestIndexName()))
	})
}
