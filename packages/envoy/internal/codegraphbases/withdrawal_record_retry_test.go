package codegraphbases

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const (
	recordRetryUnrelated = "00000000-0000-4000-8000-0000000000ee"
	recordRetryLargeCut  = 2 << 20
	recordRetryTrickle   = 64 << 10
	recordRetryLongCuts  = 4
	recordRetryOutage    = 20 * time.Second
)

type recordRetryMarks struct {
	consumer Consumer
	log      *bytes.Buffer
	scoped   string
	index    string
}

func newRecordRetryMarks(t *testing.T, withdrawn string) *recordRetryMarks {
	t.Helper()
	root := t.TempDir()
	identity := prepareContractIdentity(1000)
	engine := identity.index.Hash
	object, err := IndexObjectName(lifecycleRepo, objectTestRepositoryID, engine)
	if err != nil {
		t.Fatal(err)
	}
	marksInstalledBase(t, root, identity, lifecycleRepo, lifecycleGeneration, "fixture-west", objectTestRepositoryID)
	client := marksFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/storage/v1/b/fixture-west/o/"+object {
			t.Errorf("unexpected request %s", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		writeMarksWithdrawals(w, engine, []string{withdrawn})
	})
	log := new(bytes.Buffer)
	repoDir := filepath.Join(root, engine, lifecycleRepo)
	return &recordRetryMarks{
		consumer: Consumer{Root: root, Objects: Store{Client: client}, Log: log},
		log:      log,
		scoped:   repositoryWithdrawalPath(repoDir, lifecycleGeneration, objectTestRepositoryID),
		index:    "gs://fixture-west/" + object,
	}
}

func (m *recordRetryMarks) records() int {
	n := 0
	for _, line := range strings.Split(m.log.String(), "\n") {
		if strings.Contains(line, lifecycleGeneration) && strings.Contains(line, m.index) {
			n++
		}
	}
	return n
}

func recordRetryDenyListing(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0300); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0700) })
	if listing, err := os.Open(dir); err == nil {
		_ = listing.Close()
		t.Fatalf("UNKNOWN: %s stays readable after chmod 0300, so its directory sync cannot fail here", dir)
	}
}

func recordRetryDenyTombstones(t *testing.T, repoDir string) {
	t.Helper()
	dir := filepath.Join(repoDir, "withdrawn")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0700) })
	if probe, err := os.CreateTemp(dir, ".probe-*"); err == nil {
		_ = probe.Close()
		t.Fatalf("UNKNOWN: %s stays writable after chmod 0500, so a tombstone write cannot fail here", dir)
	}
}

// TestWithdrawalRecordAfterFailedSync fails if a withdrawal whose scoped tombstone was
// renamed into place by a marks run that then failed to sync a directory, and that a
// later marks run completed, was never logged with a record line that names the
// generation and the index that listed it (ruling 196 item 2). The failed sync is the
// tombstone's own directory, or a parent directory that the same write created.
func TestWithdrawalRecordAfterFailedSync(t *testing.T) {
	for _, leaf := range []string{"tombstone_directory", "parent_directory"} {
		t.Run(leaf, func(t *testing.T) {
			m := newRecordRetryMarks(t, lifecycleGeneration)
			denied := filepath.Dir(m.scoped)
			if leaf == "parent_directory" {
				denied = filepath.Dir(denied)
			}
			recordRetryDenyListing(t, denied)
			first := m.consumer.Marks(t.Context())
			if _, err := os.Lstat(m.scoped); err != nil || first == nil {
				t.Fatalf("UNKNOWN: the first marks run did not stop after the rename: marks = %v, scoped tombstone stat = %v\nlog:\n%s", first, err, m.log)
			}
			if err := os.Chmod(denied, 0700); err != nil {
				t.Fatal(err)
			}
			if err := m.consumer.Marks(t.Context()); err != nil {
				t.Fatalf("second marks run = %v, want success\nlog:\n%s", err, m.log)
			}
			if got := m.records(); got < 1 {
				t.Errorf("withdrawal of %s persisted after a failed directory sync has no record line naming %s: %d lines, want at least 1\nfirst marks run: %v\nlog:\n%s", lifecycleGeneration, m.index, got, first, m.log)
			}
		})
	}
}

// TestWithdrawalRecordControl fails if one marks run with no fault does not log exactly
// one record line for the withdrawal it persists, or if later marks runs log that line
// again for a withdrawal an earlier run already recorded.
func TestWithdrawalRecordControl(t *testing.T) {
	for _, tc := range []struct {
		name string
		runs int
	}{{"one_run", 1}, {"later_runs", 3}} {
		t.Run(tc.name, func(t *testing.T) {
			m := newRecordRetryMarks(t, lifecycleGeneration)
			for run := range tc.runs {
				if err := m.consumer.Marks(t.Context()); err != nil {
					t.Fatalf("marks run %d = %v\nlog:\n%s", run+1, err, m.log)
				}
			}
			if _, err := os.Lstat(m.scoped); err != nil {
				t.Fatalf("scoped tombstone after %d marks runs: %v", tc.runs, err)
			}
			if got := m.records(); got != 1 {
				t.Errorf("%d marks runs with no fault logged %d record lines naming %s, want 1\nlog:\n%s", tc.runs, got, m.index, m.log)
			}
		})
	}
}

func recordRetryEntry(f partialIndexPrepareFixture) Entry {
	entry := f.fixture.entry
	entry.Run, entry.RunSequence, entry.Kind = "fixture", 1, "full"
	entry.Created = time.Now().UTC().Truncate(time.Second)
	entry.PublishedAt = entry.Created
	return entry
}

func recordRetryIndex(f partialIndexPrepareFixture, entry Entry, withdrawn ...string) Index {
	return Index{Engine: f.fixture.engine, Entries: []Entry{entry}, Withdrawn: append([]string{}, withdrawn...), Retired: []RetiredEntry{}}
}

func recordRetryPrepareAfter(t *testing.T, leaf, withdrawn string) (Prepared, error) {
	t.Helper()
	f := newPartialIndexPrepare(t, nil)
	entry := recordRetryEntry(f)
	switch leaf {
	case "remote_base":
		f.fake.putJSON(objectTestIndexName(), recordRetryIndex(f, entry, withdrawn))
	case "installed_base":
		f.fake.putJSON(objectTestIndexName(), recordRetryIndex(f, entry))
		if result, err := f.prepare(t, objectTestBucket); err != nil || result.Generation != objectTestGeneration {
			t.Fatalf("first prepare = %+v, %v, want %s installed", result, err, objectTestGeneration)
		}
		f.fake.putJSON(objectTestIndexName(), recordRetryIndex(f, entry, withdrawn))
	case "download_recheck":
		f.fake.putJSON(objectTestIndexName(), recordRetryIndex(f, entry))
		partialIndexSwapOnDownload(f.fake, f.fixture.entry, func() {
			f.fake.putJSON(objectTestIndexName(), recordRetryIndex(f, entry, withdrawn))
		})
	default:
		t.Fatalf("unknown leaf %s", leaf)
	}
	recordRetryDenyTombstones(t, f.repoDir)
	return f.prepare(t, objectTestBucket)
}

// TestUnrelatedWithdrawalRecordFailure fails if prepare reports base-missing (exit 3)
// when it cannot write the tombstone of a withdrawn generation that it never chose
// while another base is usable: a generation that is not installed and not the one
// being downloaded, listed as withdrawn by the index that prepare reads for a remote
// base, by the supplier of an installed base, or by the index read again after the
// download.
func TestUnrelatedWithdrawalRecordFailure(t *testing.T) {
	for _, leaf := range []string{"remote_base", "installed_base", "download_recheck"} {
		t.Run(leaf, func(t *testing.T) {
			result, err := recordRetryPrepareAfter(t, leaf, recordRetryUnrelated)
			if errors.Is(err, ErrBaseMissing) {
				t.Errorf("prepare reports base-missing for a failed tombstone write of unrelated generation %s while %s is usable: %+v, %v", recordRetryUnrelated, objectTestGeneration, result, err)
			}
		})
	}
}

// TestChosenWithdrawalRecordFailure fails if prepare does not report base-missing when
// it cannot write the tombstone of the generation it would choose: the installed base
// that its supplier now withdraws, or the downloaded generation that the index read
// again after the download withdraws.
func TestChosenWithdrawalRecordFailure(t *testing.T) {
	for _, leaf := range []string{"installed_base", "download_recheck"} {
		t.Run(leaf, func(t *testing.T) {
			result, err := recordRetryPrepareAfter(t, leaf, objectTestGeneration)
			if result.Generation != "" || !errors.Is(err, ErrBaseMissing) {
				t.Errorf("prepare after a failed tombstone write of chosen generation %s = %+v, %v, want base-missing", objectTestGeneration, result, err)
			}
		})
	}
}

func recordRetryReadyFixture(t *testing.T, centralWithdrawn string) gateStorageFixture {
	t.Helper()
	fixture := gateWithdrawalFixture(t)
	fixture.index(t, gateBuckets["central"], gateRepo, gateWithdrawalIndex(t, fixture, gateBuckets["central"], []string{centralWithdrawn}, gateGeneration, gateNewer))
	fixture.index(t, gateBuckets["west"], gateRepo, gateWithdrawalIndex(t, fixture, gateBuckets["west"], nil, gateGeneration, gateNewer))
	return fixture
}

func recordRetryReadIndexes(t *testing.T, fixture gateStorageFixture) (Store, RepositoryIndexes) {
	t.Helper()
	store, _ := gateTestClients(t, fixture, true, time.Now().Add(-2*time.Hour))
	indexes, err := store.ReadRepositoryIndexes(t.Context(), gateBuckets, gateRepo, gateRepositoryIDs[gateRepo], gateHash)
	if err != nil {
		t.Fatal(err)
	}
	return store, indexes
}

func recordRetryHolds(text, typed string) bool {
	return slices.Contains(strings.Split(text, "\n"), typed)
}

func recordRetryPartialLines(text string) []string {
	return slices.DeleteFunc(strings.Split(text, "\n"), func(line string) bool { return !strings.Contains(line, "index-partial") })
}

func recordRetryErrText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// TestInvalidWithdrawnItemIsPartialRead fails if an item of an index's top-level
// withdrawn list that is not a valid generation (another letter case, or a URN around
// the generation) is dropped without the typed index-partial reason: ready passes,
// the read that lag and s5 use lists no unread index and lets NewestUsable answer,
// prepare and marks print no reason, Fetch installs the generation, or the builder's
// parent read reports a complete index (rulings 196b, 196d and 108).
func TestInvalidWithdrawnItemIsPartialRead(t *testing.T) {
	central := "index-partial: " + gateWithdrawalObject("central")
	west := partialIndexLine(objectTestBucket, objectTestIndexName())
	urn := "urn:uuid:" + objectTestGeneration
	t.Run("ready", func(t *testing.T) {
		out, err := gateWithdrawalReady(t, recordRetryReadyFixture(t, strings.ToUpper(gateNewer)), nil)
		lines := gateWithdrawalAllLines(out, err)
		if err == nil || !slices.Contains(lines, central) {
			t.Errorf("Ready = %v with no typed line %q for an invalid withdrawn item in central\n%s", err, central, strings.Join(lines, "\n"))
		}
	})
	t.Run("read_repository_indexes", func(t *testing.T) {
		store, indexes := recordRetryReadIndexes(t, recordRetryReadyFixture(t, strings.ToUpper(gateNewer)))
		entry, err := store.NewestUsable(t.Context(), gateBuckets["central"], gateRepo, gateRepositoryIDs[gateRepo], indexes)
		if !slices.Contains(indexes.Withdrawals.Unread, central) || err == nil {
			t.Errorf("ReadRepositoryIndexes lists unread %q and NewestUsable in central = %q, %v; want %q and no answer for an invalid withdrawn item", indexes.Withdrawals.Unread, entry.Generation, err, central)
		}
	})
	t.Run("prepare", func(t *testing.T) {
		f := newPartialIndexPrepare(t, nil)
		f.fake.putJSON(objectTestIndexName(), recordRetryIndex(f, recordRetryEntry(f), urn))
		result, err := f.prepare(t, objectTestBucket)
		if !recordRetryHolds(f.log.String(), west) && !recordRetryHolds(recordRetryErrText(err), west) {
			t.Errorf("prepare = %+v, %v with no typed line %q for an invalid withdrawn item\nlog:\n%s", result, err, west, f.log)
		}
	})
	t.Run("marks", func(t *testing.T) {
		m := newRecordRetryMarks(t, "urn:uuid:"+lifecycleGeneration)
		err := m.consumer.Marks(t.Context())
		if typed := "index-partial: " + m.index; !recordRetryHolds(m.log.String(), typed) {
			t.Errorf("marks = %v with no typed line %q for an invalid withdrawn item\nlog:\n%s", err, typed, m.log)
		}
	})
	t.Run("fetch", func(t *testing.T) {
		f := newPartialIndexFetch(t)
		pf := partialIndexPrepareFixture{fixture: f.fixture}
		f.fake.putJSON(objectTestIndexName(), recordRetryIndex(pf, recordRetryEntry(pf), urn))
		result, err := f.fetch(t)
		if result.Generation != "" || !recordRetryHolds(f.log.String(), west) {
			t.Errorf("Fetch = %+v, %v with an invalid withdrawn item, want no install and the typed line %q\nlog:\n%s", result, err, west, f.log)
		}
	})
	t.Run("parent_candidates", func(t *testing.T) {
		f := newPartialIndexPrepare(t, nil)
		f.fake.putJSON(objectTestIndexName(), recordRetryIndex(f, recordRetryEntry(f), urn))
		_, err := f.c.Objects.ReadParentCandidates(t.Context(), objectTestBucket, objectTestRepo, objectTestRepositoryID, f.fixture.engine.Hash)
		if !errors.Is(err, ErrIndexPartial) || !recordRetryHolds(recordRetryErrText(err), west) {
			t.Errorf("ReadParentCandidates = %v for an invalid withdrawn item, want ErrIndexPartial with the typed line %q", err, west)
		}
	})
}

// TestValidWithdrawnItemsReadWhole fails if a top-level withdrawn list whose items are
// all valid generations is reported as a partial read, or if such an item stops
// counting: ready must pass, the read must list no unread index and keep the
// withdrawal, prepare must not install the generation it withdraws, and Fetch must
// install a generation that no item withdraws, each with no index-partial line.
func TestValidWithdrawnItemsReadWhole(t *testing.T) {
	t.Run("ready", func(t *testing.T) {
		out, err := gateWithdrawalReady(t, recordRetryReadyFixture(t, gateWithdrawalOther), nil)
		if err != nil || len(recordRetryPartialLines(strings.Join(out, "\n"))) != 0 {
			t.Errorf("Ready with valid withdrawn items = %v, want a pass with no index-partial line\n%s", err, strings.Join(out, "\n"))
		}
	})
	t.Run("read_repository_indexes", func(t *testing.T) {
		store, indexes := recordRetryReadIndexes(t, recordRetryReadyFixture(t, gateWithdrawalOther))
		entry, err := store.NewestUsable(t.Context(), gateBuckets["central"], gateRepo, gateRepositoryIDs[gateRepo], indexes)
		if len(indexes.Withdrawals.Unread) != 0 || !indexes.Withdrawals.Withdrawn(gateWithdrawalOther) || err != nil || entry.Generation != gateNewer {
			t.Errorf("ReadRepositoryIndexes with valid withdrawn items lists unread %q, withdrawn(%s) = %t, NewestUsable = %q, %v; want none unread, the withdrawal kept and %s", indexes.Withdrawals.Unread, gateWithdrawalOther, indexes.Withdrawals.Withdrawn(gateWithdrawalOther), entry.Generation, err, gateNewer)
		}
	})
	t.Run("prepare", func(t *testing.T) {
		f := newPartialIndexPrepare(t, nil)
		f.fake.putJSON(objectTestIndexName(), recordRetryIndex(f, recordRetryEntry(f), objectTestGeneration))
		result, err := f.prepare(t, objectTestBucket)
		if result.Generation != "" || len(recordRetryPartialLines(f.log.String()+"\n"+recordRetryErrText(err))) != 0 {
			t.Errorf("prepare with a valid withdrawn item for %s = %+v, %v; want no install and no index-partial line\nlog:\n%s", objectTestGeneration, result, err, f.log)
		}
	})
	t.Run("fetch", func(t *testing.T) {
		f := newPartialIndexFetch(t)
		pf := partialIndexPrepareFixture{fixture: f.fixture}
		f.fake.putJSON(objectTestIndexName(), recordRetryIndex(pf, recordRetryEntry(pf), objectTestOtherGeneration))
		result, err := f.fetch(t)
		if err != nil || result.Generation != objectTestGeneration || len(recordRetryPartialLines(f.log.String())) != 0 {
			t.Errorf("Fetch with a valid withdrawn item for %s = %+v, %v; want %s installed and no index-partial line\nlog:\n%s", objectTestOtherGeneration, result, err, objectTestGeneration, f.log)
		}
	})
}

func recordRetryPublishInvalidParent(t *testing.T, parent string) (int32, error) {
	t.Helper()
	fake, store := newObjectTestStore(t)
	var requests atomic.Int32
	fake.handleRequest = func(http.ResponseWriter, *http.Request) bool {
		requests.Add(1)
		return false
	}
	entry := Entry{
		RepositoryID: objectTestRepositoryID, Generation: objectTestGeneration, Commit: objectTestCommit, Tree: objectTestTree,
		Run: "fixture", RunSequence: 2, Created: time.Now().UTC(), Kind: "update", Parent: &parent,
	}
	engine := Engine{Hash: objectTestEngineHash, Release: "v1.0.0", Settings: map[string]string{"CODEGRAPH_PARSE_TIMEOUT_MS": "1000"}}
	_, _, err := store.PublishGeneration(t.Context(), objectTestBucket, objectTestRepo, engine, entry, filepath.Join(t.TempDir(), "missing"))
	return requests.Load(), err
}

// TestPublishInvalidParentWithholdsValue fails if the refusal of a publication whose
// parent does not validate holds the parent value, text that failed validation
// (ruling 145).
func TestPublishInvalidParentWithholdsValue(t *testing.T) {
	const planted = "PLANTED-PARENT-VALUE"
	_, err := recordRetryPublishInvalidParent(t, planted)
	if err == nil || strings.Contains(err.Error(), planted) {
		t.Errorf("publication with an invalid parent = %v; want a refusal that holds the parent value %q nowhere", err, planted)
	}
}

// TestPublishInvalidParentRefusedBeforeRequest fails if a publication whose parent does
// not validate is not refused, or sends any request to the store before the refusal.
func TestPublishInvalidParentRefusedBeforeRequest(t *testing.T) {
	requests, err := recordRetryPublishInvalidParent(t, strings.ToUpper(objectTestOtherGeneration)+"-X")
	if err == nil || requests != 0 {
		t.Errorf("publication with an invalid parent = %v after %d store requests, want a refusal before any request", err, requests)
	}
}

func recordRetryMediaReads(t *testing.T) []reopenBoundRead {
	t.Helper()
	var reads []reopenBoundRead
	for _, kind := range reopenBoundReads() {
		if kind.name == "manifest" || kind.name == "database" {
			reads = append(reads, kind)
		}
	}
	if len(reads) != 2 {
		t.Fatalf("UNKNOWN: found %d of the manifest and database reads", len(reads))
	}
	return reads
}

// TestMediaReadOutageEndsWithoutDeadline fails if a manifest read (ReadManifest) or a
// database read (Download) under a context with no deadline keeps retrying an outage:
// when every response is a 503, or every connection is refused, the read must fail on
// its own within 20 s. The context is cancelled only after the 20 s wait.
func TestMediaReadOutageEndsWithoutDeadline(t *testing.T) {
	for _, kind := range recordRetryMediaReads(t) {
		for _, outage := range []string{reopenBoundUnavailable, "connection_refused"} {
			t.Run(kind.name+"/"+outage, func(t *testing.T) {
				t.Parallel()
				s := newReopenBoundStore(t)
				s.serveMedia(kind.object(s), reopenBoundUnavailable)
				if outage == "connection_refused" {
					s.store = reopenBoundRefusedStore(t)
				}
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				done := make(chan error, 1)
				began := time.Now()
				go func() {
					_, err := kind.read(ctx, s)
					done <- err
				}()
				select {
				case err := <-done:
					t.Logf("%s read with %s ended on its own after %s and %d fixture requests: %v", kind.name, outage, time.Since(began).Round(time.Millisecond), s.requests.Load(), err)
					if err == nil {
						t.Errorf("%s read succeeded during %s", kind.name, outage)
					}
				case <-time.After(recordRetryOutage):
					cancel()
					err := <-done
					t.Errorf("%s read with %s and no deadline kept retrying for %s after %d fixture requests (%v); want a failure on its own", kind.name, outage, recordRetryOutage, s.requests.Load(), err)
				}
			})
		}
	}
}

// TestMediaReadOutageRecovers fails if a manifest read or a database read does not
// succeed after three requests when two 503 responses come before a whole one: the
// bound on attempts must still leave room for a short outage.
func TestMediaReadOutageRecovers(t *testing.T) {
	for _, kind := range recordRetryMediaReads(t) {
		t.Run(kind.name+"/"+reopenBoundRecovery, func(t *testing.T) {
			s := newReopenBoundStore(t)
			s.serveMedia(kind.object(s), reopenBoundRecovery)
			_, err := kind.read(t.Context(), s)
			if requests := s.requests.Load(); err != nil || requests != 3 {
				t.Errorf("%s read with %s = %v after %d requests, want success after 3", kind.name, reopenBoundRecovery, err, requests)
			}
		})
	}
}

func recordRetryDatabase(t *testing.T, size int) (*reopenBoundStore, reopenBoundRead) {
	t.Helper()
	payload := make([]byte, size)
	if _, err := rand.NewChaCha8([32]byte{1}).Read(payload); err != nil {
		t.Fatal(err)
	}
	for _, kind := range reopenBoundReads() {
		if kind.name == "database" {
			s := newReopenBoundStore(t)
			kind.enlarge(s, payload)
			return s, kind
		}
	}
	t.Fatal("UNKNOWN: no database read")
	return nil, reopenBoundRead{}
}

func recordRetryServeCuts(s *reopenBoundStore, object string, cuts int32, step int) {
	path := "/storage/v1/b/" + objectTestBucket + "/o/" + object
	s.fake.handleRequest = func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != http.MethodGet || r.URL.Path != path || r.URL.Query().Get("alt") != "media" {
			return false
		}
		request := s.requests.Add(1)
		generation, raw := s.stored(object)
		start := 0
		if spec, ranged := strings.CutPrefix(r.Header.Get("Range"), "bytes="); ranged {
			first, _, _ := strings.Cut(spec, "-")
			offset, err := strconv.Atoi(first)
			if err != nil || offset < 0 || offset >= len(raw) {
				storageTestHTTPError(w, http.StatusRequestedRangeNotSatisfiable, "fixture cannot serve the requested range")
				return true
			}
			start = offset
		}
		body := raw[start:]
		w.Header().Set("X-Goog-Generation", strconv.FormatInt(generation, 10))
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		status := http.StatusOK
		if start > 0 {
			status = http.StatusPartialContent
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, len(raw)-1, len(raw)))
		}
		if cuts < 0 || request <= cuts {
			body = body[:min(step, len(body))]
		}
		w.WriteHeader(status)
		_, _ = w.Write(body)
		_ = http.NewResponseController(w).Flush()
		return true
	}
}

// TestLongReadResumesAfterProgress fails if a database download whose first four
// responses each break off after 2 MiB of new bytes does not finish with the fifth
// response, which returns the rest: a response that made that much progress must not
// use up the read's request budget.
func TestLongReadResumesAfterProgress(t *testing.T) {
	t.Run("database", func(t *testing.T) {
		s, kind := recordRetryDatabase(t, recordRetryLongCuts*recordRetryLargeCut+recordRetryLargeCut/2)
		recordRetryServeCuts(s, kind.object(s), recordRetryLongCuts, recordRetryLargeCut)
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		_, err := kind.read(ctx, s)
		if requests := s.requests.Load(); err != nil || requests != recordRetryLongCuts+1 {
			t.Errorf("download broken off %d times, each after %d new bytes, stopped a read that made progress: %v after %d requests, want success after %d", recordRetryLongCuts, recordRetryLargeCut, err, requests, recordRetryLongCuts+1)
		}
	})
}

// TestLongReadWithoutProgressEnds fails if a database download whose every response
// breaks off after 64 KiB keeps sending requests: it must fail on its own with
// ErrStoreRequestLimit after a few requests, far fewer than the object needs at that
// rate.
func TestLongReadWithoutProgressEnds(t *testing.T) {
	t.Run("database", func(t *testing.T) {
		const size = recordRetryLongCuts*recordRetryLargeCut + recordRetryLargeCut/2
		s, kind := recordRetryDatabase(t, size)
		recordRetryServeCuts(s, kind.object(s), -1, recordRetryTrickle)
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		_, err := kind.read(ctx, s)
		if requests := s.requests.Load(); !errors.Is(err, ErrStoreRequestLimit) || requests > reopenBoundCeiling {
			t.Errorf("download broken off after every %d bytes = %v after %d requests (a whole read needs about %d); want ErrStoreRequestLimit after at most %d", recordRetryTrickle, err, requests, size/recordRetryTrickle, reopenBoundCeiling)
		}
	})
}
