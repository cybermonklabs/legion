package codegraphbases

import (
	"bytes"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

type fetchRecheckFixture struct {
	partialIndexFetchFixture
	central *objectTestServer
}

func fetchRecheckBucket(t *testing.T, primary *objectTestServer, bucket string) *objectTestServer {
	t.Helper()
	prior := primary.handleRequest
	secondary := publicationTimestampBucket(t, primary, bucket)
	routed := primary.handleRequest
	primary.handleRequest = func(w http.ResponseWriter, r *http.Request) bool {
		return routed(w, r) || prior != nil && prior(w, r)
	}
	putConsumerAuditSources(secondary, 1, objectTestRepositoryID)
	return secondary
}

func copyFetchRecheckObjects(to, from *objectTestServer, entry Entry) {
	for _, ref := range []ObjectRef{entry.Manifest, entry.Database} {
		from.mu.Lock()
		data := from.objects[ref.Object][ref.ObjectGeneration]
		from.mu.Unlock()
		to.mu.Lock()
		if to.objects[ref.Object] == nil {
			to.objects[ref.Object] = make(map[int64][]byte)
		}
		to.objects[ref.Object][ref.ObjectGeneration] = data
		to.live[ref.Object] = ref.ObjectGeneration
		to.next = max(to.next, ref.ObjectGeneration)
		to.mu.Unlock()
	}
}

func newFetchRecheckFixture(t *testing.T) fetchRecheckFixture {
	t.Helper()
	useUnknownTestRegion(t)
	f := newPartialIndexFetch(t)
	central := fetchRecheckBucket(t, f.fake, partialIndexCentralBucket)
	copyFetchRecheckObjects(central, f.fake, f.fixture.entry)
	prepareFixtureIndex(t, central, f.fixture, f.fixture.entry)
	f.c.Buckets = BucketPair{"a-west": objectTestBucket, "b-central": partialIndexCentralBucket}
	return fetchRecheckFixture{partialIndexFetchFixture: f, central: central}
}

func newFetchSupplierFixture(t *testing.T) fetchRecheckFixture {
	t.Helper()
	f := newPartialIndexFetch(t)
	if result, err := f.fetch(t); err != nil || result.Generation != objectTestGeneration {
		t.Fatalf("fixture Fetch from west = %+v, %v, want generation %s installed", result, err, objectTestGeneration)
	}
	useUnknownTestRegion(t)
	for _, bucket := range []string{partialIndexMirrorBucket, partialIndexCentralBucket} {
		prepareFixtureIndex(t, fetchRecheckBucket(t, f.fake, bucket), f.fixture, f.fixture.entry)
	}
	f.c.Buckets = BucketPair{"a-mirror": partialIndexMirrorBucket, "b-central": partialIndexCentralBucket}
	return fetchRecheckFixture{partialIndexFetchFixture: f}
}

type westIndexPartialMode int

const (
	westPartialAlways westIndexPartialMode = iota
	westPartialAfterDownload
	westPartialFirstRead
)

func serveWestIndexPartial(fake *objectTestServer, entry Entry, kind partialIndexKind, mode westIndexPartialMode) {
	route := fake.handleRequest
	index := "/storage/v1/b/" + objectTestBucket + "/o/" + objectTestIndexName()
	database := "/storage/v1/b/" + objectTestBucket + "/o/" + entry.Database.Object
	var downloaded atomic.Bool
	var reads atomic.Int32
	fake.handleRequest = func(w http.ResponseWriter, r *http.Request) bool {
		media := r.Method == http.MethodGet && r.URL.Query().Get("alt") == "media"
		if media && r.URL.Path == database {
			downloaded.Store(true)
		}
		if media && r.URL.Path == index {
			partial := true
			switch mode {
			case westPartialAfterDownload:
				partial = downloaded.Load()
			case westPartialFirstRead:
				partial = r.URL.Query().Get("generation") != "" || reads.Add(1) == 1
			}
			if partial {
				servePartialIndex(w, r, kind)
				return true
			}
		}
		return route != nil && route(w, r)
	}
}

func denyFetchRecheckTombstone(t *testing.T, repoDir string) {
	t.Helper()
	dir := filepath.Join(repoDir, "withdrawn", "by-repository", "123456789")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	probe, err := os.CreateTemp(dir, ".probe-*")
	if err == nil {
		probe.Close()
		t.Fatalf("fixture allowed a tombstone write in %s as UID %d", dir, os.Geteuid())
	}
	if !errors.Is(err, os.ErrPermission) {
		t.Fatalf("fixture did not deny a tombstone write in %s: %v", dir, err)
	}
}

func requirePartialIndexRead(t *testing.T, log string, err error, bucket, object string) {
	t.Helper()
	line := partialIndexLine(bucket, object)
	if !strings.Contains(log, line) && (err == nil || !strings.Contains(err.Error(), line)) {
		t.Fatalf("fixture: no partial read of gs://%s/%s (err %v); log:\n%s", bucket, object, err, log)
	}
	if errors.Is(err, ErrObjectIntegrity) {
		t.Fatalf("fixture: the partial read's cause is an integrity failure, which stops on its own: %v", err)
	}
}

func requireCompleteIndexReads(t *testing.T, log string, err error) {
	t.Helper()
	if strings.Contains(log, "index-partial") || err != nil && strings.Contains(err.Error(), "index-partial") {
		t.Fatalf("fixture: a read was partial (err %v); log:\n%s", err, log)
	}
}

func baseMissingText(err error) string {
	switch e := err.(type) {
	case interface{ Unwrap() []error }:
		for _, inner := range e.Unwrap() {
			if inner == ErrBaseMissing {
				return err.Error()
			}
		}
		for _, inner := range e.Unwrap() {
			if text := baseMissingText(inner); text != "" {
				return text
			}
		}
	case interface{ Unwrap() error }:
		if e.Unwrap() == ErrBaseMissing {
			return err.Error()
		}
		return baseMissingText(e.Unwrap())
	}
	return ""
}

func checkNothingInstalled(t *testing.T, repoDir string) {
	t.Helper()
	base := filepath.Join(repoDir, "bases", objectTestGeneration)
	if _, err := os.Lstat(base); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("generation %s is installed at %s (stat: %v), want no install from any bucket", objectTestGeneration, base, err)
	}
}

func checkNotDownloaded(t *testing.T, fake *objectTestServer, bucket string, entry Entry) {
	t.Helper()
	if consumerAuditReadMedia(fake, entry.Database.Object) {
		t.Errorf("downloaded generation %s from %s after a parsed withdrawal of it", objectTestGeneration, bucket)
	}
}

// TestFetchDownloadRecheckPartialWithdrawalStopsWhenTombstoneFails fails if Fetch,
// after west's post-download recheck reads west's index only partly (a body cut
// after the withdrawal parsed) and the tombstone write fails, goes on to central:
// it must install nothing, download nothing from central, and return a named
// base-missing withdrawal that names the generation and keeps the recheck cause
// and the tombstone error.
func TestFetchDownloadRecheckPartialWithdrawalStopsWhenTombstoneFails(t *testing.T) {
	for _, leaf := range []string{
		"installs_nothing", "stops_before_next_bucket", "error_matches_named_withdrawal",
		"error_matches_base_missing", "base_missing_names_generation", "error_keeps_recheck_cause_and_tombstone_error",
	} {
		t.Run(leaf, func(t *testing.T) {
			f := newFetchRecheckFixture(t)
			kind := partialIndexKindNamed(t, "truncated_body", objectTestEngineHash, objectTestRepositoryID, objectTestGeneration)
			serveWestIndexPartial(f.fake, f.fixture.entry, kind, westPartialAfterDownload)
			denyFetchRecheckTombstone(t, f.repoDir)
			result, err := f.fetch(t)
			requirePartialIndexRead(t, f.log.String(), err, objectTestBucket, objectTestIndexName())
			switch leaf {
			case "installs_nothing":
				if result != (Prepared{}) || err == nil {
					t.Errorf("Fetch = %+v, %v, want a refusal of generation %s, which west's partial recheck withdraws", result, err, objectTestGeneration)
				}
				checkNothingInstalled(t, f.repoDir)
			case "stops_before_next_bucket":
				checkNotDownloaded(t, f.central, partialIndexCentralBucket, f.fixture.entry)
			case "error_matches_named_withdrawal":
				if !errors.Is(err, errNamedWithdrawal) {
					t.Errorf("Fetch error %v does not match the named withdrawal that stops Fetch", err)
				}
			case "error_matches_base_missing":
				if !errors.Is(err, ErrBaseMissing) {
					t.Errorf("Fetch error %v does not match base-missing", err)
				}
			case "base_missing_names_generation":
				if text := baseMissingText(err); !strings.Contains(text, objectTestGeneration) {
					t.Errorf("base-missing error %q does not name generation %s (Fetch error %v)", text, objectTestGeneration, err)
				}
			case "error_keeps_recheck_cause_and_tombstone_error":
				if !errors.Is(err, ErrIndexPartial) || !errors.Is(err, os.ErrPermission) {
					t.Errorf("Fetch error %v lost the partial recheck cause or the tombstone write error", err)
				}
			}
		})
	}
}

// TestFetchInstalledSupplierPartialWithdrawalStopsWhenTombstoneFails fails if
// Fetch, after the installed base's supplier index reads only partly and
// withdraws the generation and the tombstone write fails, goes on to the next
// candidate and returns the generation when the supplier's next read no longer
// lists the withdrawal; it must return a named base-missing withdrawal that
// names the generation and keeps the recheck cause and the tombstone error.
func TestFetchInstalledSupplierPartialWithdrawalStopsWhenTombstoneFails(t *testing.T) {
	for _, leaf := range []string{
		"returns_no_generation", "error_matches_named_withdrawal", "error_matches_base_missing",
		"base_missing_names_generation", "error_keeps_recheck_cause_and_tombstone_error",
	} {
		t.Run(leaf, func(t *testing.T) {
			f := newFetchSupplierFixture(t)
			kind := partialIndexKindNamed(t, "truncated_body", objectTestEngineHash, objectTestRepositoryID, objectTestGeneration)
			serveWestIndexPartial(f.fake, f.fixture.entry, kind, westPartialFirstRead)
			denyFetchRecheckTombstone(t, f.repoDir)
			result, err := f.fetch(t)
			requirePartialIndexRead(t, f.log.String(), err, objectTestBucket, objectTestIndexName())
			switch leaf {
			case "returns_no_generation":
				if result != (Prepared{}) || err == nil {
					t.Errorf("Fetch = %+v, %v, want a refusal of generation %s, which the installed supplier's partial read withdraws", result, err, objectTestGeneration)
				}
			case "error_matches_named_withdrawal":
				if !errors.Is(err, errNamedWithdrawal) {
					t.Errorf("Fetch error %v does not match the named withdrawal that stops Fetch", err)
				}
			case "error_matches_base_missing":
				if !errors.Is(err, ErrBaseMissing) {
					t.Errorf("Fetch error %v does not match base-missing", err)
				}
			case "base_missing_names_generation":
				if text := baseMissingText(err); !strings.Contains(text, objectTestGeneration) {
					t.Errorf("base-missing error %q does not name generation %s (Fetch error %v)", text, objectTestGeneration, err)
				}
			case "error_keeps_recheck_cause_and_tombstone_error":
				if !errors.Is(err, ErrIndexPartial) || !errors.Is(err, os.ErrPermission) {
					t.Errorf("Fetch error %v lost the partial recheck cause or the tombstone write error", err)
				}
			}
		})
	}
}

// TestPartialWithdrawalTombstoneControls fails if a parsed withdrawal stops being
// honoured on the paths that already honour it: a partial recheck whose tombstone
// write succeeds, a complete recheck whose tombstone write fails, Fetch's index
// read, prepare's download recheck and selection, and marks; or if a partial
// recheck that withdraws only another generation stops Fetch from installing.
func TestPartialWithdrawalTombstoneControls(t *testing.T) {
	truncated := func(t *testing.T, generation string) partialIndexKind {
		return partialIndexKindNamed(t, "truncated_body", objectTestEngineHash, objectTestRepositoryID, generation)
	}
	withdrawn := func(engine Engine) Index { return Index{Engine: engine, Withdrawn: []string{objectTestGeneration}} }
	t.Run("fetch_download_recheck_partial_tombstone_written", func(t *testing.T) {
		f := newFetchRecheckFixture(t)
		serveWestIndexPartial(f.fake, f.fixture.entry, truncated(t, objectTestGeneration), westPartialAfterDownload)
		result, err := f.fetch(t)
		requirePartialIndexRead(t, f.log.String(), err, objectTestBucket, objectTestIndexName())
		if result != (Prepared{}) || !errors.Is(err, ErrBaseMissing) || !strings.Contains(baseMissingText(err), objectTestGeneration) {
			t.Errorf("Fetch = %+v, %v, want base-missing naming generation %s after west's partial recheck withdrew it", result, err, objectTestGeneration)
		}
		checkNothingInstalled(t, f.repoDir)
		checkNotDownloaded(t, f.central, partialIndexCentralBucket, f.fixture.entry)
		assertPartialIndexTombstones(t, f.repoDir, objectTestGeneration, true)
	})
	t.Run("fetch_download_recheck_complete_tombstone_fails", func(t *testing.T) {
		f := newFetchRecheckFixture(t)
		partialIndexSwapOnDownload(f.fake, f.fixture.entry, func() { f.fake.putJSON(objectTestIndexName(), withdrawn(f.fixture.engine)) })
		denyFetchRecheckTombstone(t, f.repoDir)
		result, err := f.fetch(t)
		requireCompleteIndexReads(t, f.log.String(), err)
		if result != (Prepared{}) || !errors.Is(err, errNamedWithdrawal) || !errors.Is(err, ErrBaseMissing) || !errors.Is(err, os.ErrPermission) {
			t.Errorf("Fetch = %+v, %v, want a named base-missing withdrawal holding the tombstone error", result, err)
		}
		checkNothingInstalled(t, f.repoDir)
		checkNotDownloaded(t, f.central, partialIndexCentralBucket, f.fixture.entry)
		assertPartialIndexTombstones(t, f.repoDir, objectTestGeneration, false)
	})
	t.Run("fetch_download_recheck_partial_other_generation", func(t *testing.T) {
		f := newFetchRecheckFixture(t)
		serveWestIndexPartial(f.fake, f.fixture.entry, truncated(t, objectTestOtherGeneration), westPartialAfterDownload)
		result, err := f.fetch(t)
		requirePartialIndexRead(t, f.log.String(), err, objectTestBucket, objectTestIndexName())
		if err != nil || result.Generation != objectTestGeneration {
			t.Fatalf("Fetch = %+v, %v, want generation %s from central, which no parsed entry withdraws", result, err, objectTestGeneration)
		}
		supplier, err := os.ReadFile(filepath.Join(f.repoDir, "bases", objectTestGeneration, "source-bucket"))
		if err != nil || string(supplier) != partialIndexCentralBucket+"\n" {
			t.Errorf("installed source-bucket = %q, %v, want %q", supplier, err, partialIndexCentralBucket+"\n")
		}
		assertPartialIndexTombstones(t, f.repoDir, objectTestGeneration, false)
	})
	t.Run("fetch_index_read_partial_tombstone_fails", func(t *testing.T) {
		f := newFetchRecheckFixture(t)
		serveWestIndexPartial(f.fake, f.fixture.entry, truncated(t, objectTestGeneration), westPartialAlways)
		denyFetchRecheckTombstone(t, f.repoDir)
		result, err := f.fetch(t)
		requirePartialIndexRead(t, f.log.String(), err, objectTestBucket, objectTestIndexName())
		if result != (Prepared{}) || err == nil || !errors.Is(err, os.ErrPermission) {
			t.Errorf("Fetch = %+v, %v, want a refusal holding the tombstone error after west's partial index read", result, err)
		}
		checkNothingInstalled(t, f.repoDir)
		checkNotDownloaded(t, f.fake, objectTestBucket, f.fixture.entry)
		checkNotDownloaded(t, f.central, partialIndexCentralBucket, f.fixture.entry)
	})
	t.Run("fetch_installed_supplier_partial_tombstone_written", func(t *testing.T) {
		f := newFetchSupplierFixture(t)
		serveWestIndexPartial(f.fake, f.fixture.entry, truncated(t, objectTestGeneration), westPartialFirstRead)
		result, err := f.fetch(t)
		requirePartialIndexRead(t, f.log.String(), err, objectTestBucket, objectTestIndexName())
		if result != (Prepared{}) || !errors.Is(err, ErrBaseMissing) || !strings.Contains(baseMissingText(err), objectTestGeneration) {
			t.Errorf("Fetch = %+v, %v, want base-missing naming generation %s after the installed supplier's partial read withdrew it", result, err, objectTestGeneration)
		}
		assertPartialIndexTombstones(t, f.repoDir, objectTestGeneration, true)
		if _, err := os.Lstat(filepath.Join(f.repoDir, "bases", objectTestGeneration, "withdrawn")); err != nil {
			t.Errorf("installed base has no withdrawn marker: %v", err)
		}
	})
	t.Run("fetch_installed_supplier_complete_tombstone_fails", func(t *testing.T) {
		f := newFetchSupplierFixture(t)
		f.fake.putJSON(objectTestIndexName(), withdrawn(f.fixture.engine))
		denyFetchRecheckTombstone(t, f.repoDir)
		result, err := f.fetch(t)
		requireCompleteIndexReads(t, f.log.String(), err)
		if result != (Prepared{}) || !errors.Is(err, errNamedWithdrawal) || !errors.Is(err, ErrBaseMissing) || !errors.Is(err, os.ErrPermission) {
			t.Errorf("Fetch = %+v, %v, want a named base-missing withdrawal holding the tombstone error", result, err)
		}
		assertPartialIndexTombstones(t, f.repoDir, objectTestGeneration, false)
	})
	t.Run("prepare_download_recheck_partial_tombstone_fails", func(t *testing.T) {
		f := newPartialIndexPrepare(t, nil)
		copyFetchRecheckObjects(f.central, f.fake, f.fixture.entry)
		prepareFixtureIndex(t, f.central, f.fixture, f.fixture.entry)
		prepareFixtureIndex(t, f.fake, f.fixture, f.fixture.entry)
		serveWestIndexPartial(f.fake, f.fixture.entry, truncated(t, objectTestGeneration), westPartialAfterDownload)
		denyFetchRecheckTombstone(t, f.repoDir)
		result, err := f.prepare(t, objectTestBucket, partialIndexCentralBucket)
		requirePartialIndexRead(t, f.log.String(), err, objectTestBucket, objectTestIndexName())
		if !consumerAuditReadMedia(f.fake, f.fixture.entry.Database.Object) {
			t.Fatal("fixture: prepare did not download west's generation before the recheck")
		}
		if result != (Prepared{}) || err == nil || !errors.Is(err, os.ErrPermission) {
			t.Errorf("prepare = %+v, %v, want a refusal holding the tombstone error after west's partial recheck", result, err)
		}
		checkNothingInstalled(t, f.repoDir)
		checkNotDownloaded(t, f.central, partialIndexCentralBucket, f.fixture.entry)
	})
	t.Run("prepare_selection_partial_tombstone_fails", func(t *testing.T) {
		kind := truncated(t, objectTestGeneration)
		f := newPartialIndexPrepare(t, func(w http.ResponseWriter, r *http.Request) { servePartialIndex(w, r, kind) })
		denyFetchRecheckTombstone(t, f.repoDir)
		result, err := f.prepare(t, objectTestBucket, partialIndexCentralBucket)
		requirePartialIndexRead(t, f.log.String(), err, partialIndexCentralBucket, objectTestIndexName())
		if result != (Prepared{}) || err == nil || !errors.Is(err, os.ErrPermission) {
			t.Errorf("prepare = %+v, %v, want a refusal holding the tombstone error after central's partial index read", result, err)
		}
		checkNothingInstalled(t, f.repoDir)
		checkNotDownloaded(t, f.fake, objectTestBucket, f.fixture.entry)
	})
	t.Run("marks_partial_tombstone_fails", func(t *testing.T) {
		identity := prepareContractIdentity(1000)
		engine := identity.index.Hash
		indexObject := "v1/forge.example/team/project/repositories/123456789/engines/" + engine + "/index.json"
		root := t.TempDir()
		repoDir := filepath.Join(root, engine, lifecycleRepo)
		marksInstalledBase(t, root, identity, lifecycleRepo, lifecycleGeneration, "fixture-west", objectTestRepositoryID)
		marksInstalledBase(t, root, identity, lifecycleRepo, lifecycleOtherGeneration, "fixture-central", objectTestRepositoryID)
		kind := partialIndexKindNamed(t, "truncated_body", engine, objectTestRepositoryID, lifecycleGeneration)
		client := marksFixture(t, func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/storage/v1/b/fixture-west/o/" + indexObject:
				writeMarksWithdrawals(w, engine, nil)
			case "/storage/v1/b/fixture-central/o/" + indexObject:
				servePartialIndex(w, r, kind)
			default:
				t.Errorf("unexpected request %s", r.URL.Path)
				http.NotFound(w, r)
			}
		})
		denyFetchRecheckTombstone(t, repoDir)
		var log bytes.Buffer
		c := Consumer{Root: root, Objects: Store{Client: client}, Log: &log}
		err := c.Marks(t.Context())
		requirePartialIndexRead(t, log.String(), err, "fixture-central", indexObject)
		if !errors.Is(err, os.ErrPermission) {
			t.Errorf("Marks = %v, want the failed tombstone write for the withdrawal that central's partial read lists", err)
		}
	})
}
