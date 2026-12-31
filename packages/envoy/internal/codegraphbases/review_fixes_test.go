package codegraphbases

import (
	"errors"
	"math"
	"net/http"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"google.golang.org/api/googleapi"
)

func reviewFixesLines(log string, err error) []string {
	text := log
	if err != nil {
		text += err.Error() + "\n"
	}
	return strings.Split(strings.TrimSuffix(text, "\n"), "\n")
}

func reviewFixesCount(lines []string, want string) int {
	n := 0
	for _, line := range lines {
		if line == want {
			n++
		}
	}
	return n
}

func reviewFixesReasonOnce(t *testing.T, lines []string, kind string, want ...string) {
	t.Helper()
	for _, reason := range want {
		if n := reviewFixesCount(lines, reason); n != 1 {
			t.Errorf("%d lines equal to %q, want exactly 1:\n%s", n, reason, strings.Join(lines, "\n"))
		}
	}
	for _, line := range lines {
		if strings.Contains(line, kind) && !slices.Contains(want, line) {
			t.Errorf("line %q holds %s with other text, want only %q:\n%s", line, kind, want, strings.Join(lines, "\n"))
		}
	}
}

func reviewFixesOutcomeOnce(t *testing.T, log string, err error, kind string, want ...string) {
	t.Helper()
	if err != nil {
		for _, reason := range want {
			if n := reviewFixesCount(strings.Split(err.Error(), "\n"), reason); n != 1 {
				t.Errorf("failed command's error holds %d lines equal to %q, want exactly 1:\n%v", n, reason, err)
			}
		}
	}
	reviewFixesReasonOnce(t, reviewFixesLines(log, err), kind, want...)
}

func reviewFixesFailedOnce(t *testing.T, log string, err error, kind string, want ...string) {
	t.Helper()
	if err == nil {
		t.Errorf("command succeeded, want a failure whose error holds %q", want)
	}
	reviewFixesOutcomeOnce(t, log, err, kind, want...)
}

func reviewFixesFault(t *testing.T, name string) indexReadFault {
	t.Helper()
	faults := indexReadFaults()
	at := slices.IndexFunc(faults, func(fault indexReadFault) bool { return fault.name == name })
	if at < 0 {
		t.Fatalf("no index read fault %q", name)
	}
	return faults[at]
}

func reviewFixesRecordOnce(t *testing.T, log, generation, bucket string) {
	t.Helper()
	record := partialIndexRecord(generation, bucket, objectTestIndexName())
	if n := reviewFixesCount(strings.Split(log, "\n"), record); n != 1 {
		t.Errorf("log holds %d record lines %q, want 1:\n%s", n, record, log)
	}
}

var reviewFixesOtherGenerationFaults = []string{"entry_decode_failure", "wrong_repository_id", "missing_withdrawn_member", "null_generation"}

var reviewFixesNoBodyModes = []string{"generation_omitted", "empty_body", "cut_before_first_byte"}

func reviewFixesNoBody(mode string, body []byte) func(http.ResponseWriter, *http.Request) {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("generation") != "" {
			storageTestHTTPError(w, http.StatusForbidden, "fixture refuses the resumed index read")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch mode {
		case "generation_omitted":
			w.Header().Set("Content-Length", strconv.Itoa(len(body)))
			_, _ = w.Write(body)
		case "empty_body":
			w.Header().Set("X-Goog-Generation", "7")
			w.Header().Set("Content-Length", "0")
		case "cut_before_first_byte":
			w.Header().Set("X-Goog-Generation", "7")
			w.Header().Set("Content-Length", strconv.Itoa(len(body)))
			w.WriteHeader(http.StatusOK)
			_ = http.NewResponseController(w).Flush()
		case "cut_after_first_bytes":
			w.Header().Set("X-Goog-Generation", "7")
			w.Header().Set("Content-Length", strconv.Itoa(len(body)))
			_, _ = w.Write(body[:len(body)/2])
			_ = http.NewResponseController(w).Flush()
		}
	}
}

func reviewFixesReadyServing(t *testing.T, serve func([]byte) func(http.ResponseWriter, *http.Request)) ([]string, error) {
	t.Helper()
	fixture := gateWithdrawalFixture(t)
	for _, region := range []string{"central", "west"} {
		fixture.index(t, gateBuckets[region], gateRepo, gateWithdrawalIndex(t, fixture, gateBuckets[region], nil, gateGeneration))
	}
	key := gateWithdrawalIndexKey("central")
	handler := serve(slices.Clone(fixture.objects[key]))
	wrap := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if gateWithdrawalIndexRead(r, key) {
				handler(w, r)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
	return gateWithdrawalReady(t, fixture, wrap)
}

// TestReviewFixesFailedPrepareLineOnce fails if a prepare that fails after a partial
// index read does not hold, in its error, exactly one line equal to the typed reason
// naming that index object, or if its stderr (its log, then its error, as main prints
// them) holds that line more than once or holds the reason with other text, such as
// the storage error of the read. Its cases also keep the other checks of the cases
// they replace: the parsed withdrawal of central's partly read index stops prepare
// and writes its tombstones and one record line, and a partial recheck, a failed
// registration of an installed base and low disk refuse the base.
func TestReviewFixesFailedPrepareLineOnce(t *testing.T) {
	central := partialIndexLine(partialIndexCentralBucket, objectTestIndexName())
	west := partialIndexLine(objectTestBucket, objectTestIndexName())
	for _, kind := range partialIndexKinds(objectTestEngineHash, objectTestRepositoryID, objectTestGeneration) {
		t.Run("salvage/"+kind.name, func(t *testing.T) {
			f := newPartialIndexPrepare(t, func(w http.ResponseWriter, r *http.Request) { servePartialIndex(w, r, kind) })
			result, err := f.prepare(t, objectTestBucket, partialIndexCentralBucket)
			if result.Generation != "" {
				t.Fatalf("prepare installed %s from west although central's partly read index withdraws it: %+v, %v", result.Generation, result, err)
			}
			lifecycleExists(t, filepath.Join(f.repoDir, "bases", objectTestGeneration), false)
			assertPartialIndexTombstones(t, f.repoDir, objectTestGeneration, true)
			reviewFixesFailedOnce(t, f.log.String(), err, "index-partial", central)
			reviewFixesRecordOnce(t, f.log.String(), objectTestGeneration, partialIndexCentralBucket)
		})
	}
	t.Run("recheck/prepare_download_recheck", func(t *testing.T) {
		f := newPartialIndexPrepare(t, nil)
		body := partialIndexKindNamed(t, "engine_hash_mismatch", objectTestEngineHash, objectTestRepositoryID, objectTestGeneration).body
		partialIndexSwapOnDownload(f.fake, f.fixture.entry, func() { f.fake.put(objectTestIndexName(), body) })
		result, err := f.prepare(t, objectTestBucket)
		if result.Generation != "" || err == nil {
			t.Fatalf("prepare = %+v, %v, want a refusal after the partial recheck", result, err)
		}
		lifecycleExists(t, filepath.Join(f.repoDir, "bases", objectTestGeneration), false)
		assertPartialIndexTombstones(t, f.repoDir, objectTestGeneration, true)
		reviewFixesFailedOnce(t, f.log.String(), err, "index-partial", west)
		reviewFixesRecordOnce(t, f.log.String(), objectTestGeneration, objectTestBucket)
	})
	for _, change := range []string{"skipped_entry", "partly_read_body"} {
		t.Run("failure/"+change, func(t *testing.T) {
			f := newPartialIndexPrepare(t, nil)
			body := partialIndexKindNamed(t, "engine_hash_mismatch", objectTestEngineHash, objectTestRepositoryID, objectTestOtherGeneration).body
			if change == "skipped_entry" {
				body = indexReadPrepareIndex(t, f, reviewFixesFault(t, "unreadable_generation"))
			}
			partialIndexSwapOnDownload(f.fake, f.fixture.entry, func() { f.fake.put(objectTestIndexName(), body) })
			result, err := f.prepare(t, objectTestBucket)
			if result.Generation != "" || err == nil {
				t.Fatalf("prepare = %+v, %v, want a refusal after the partial recheck of the index", result, err)
			}
			reviewFixesFailedOnce(t, f.log.String(), err, "index-partial", west)
		})
	}
	t.Run("failure/installed_base_fails_to_register", func(t *testing.T) {
		f := newPartialIndexPrepare(t, nil)
		f.c.Buckets = BucketPair{"west": objectTestBucket}
		if result, err := f.prepare(t, objectTestBucket); err != nil || result.Generation != objectTestGeneration {
			t.Fatalf("first prepare = %+v, %v, want %s installed", result, err, objectTestGeneration)
		}
		f.fake.put(objectTestIndexName(), indexReadPrepareIndex(t, f, reviewFixesFault(t, "entry_decode_failure")))
		lifecycleWrite(t, filepath.Join(f.repoDir, "newest"), "not-a-generation\n")
		f.log.Reset()
		result, err := f.prepare(t, objectTestBucket)
		if result.Generation != "" || err == nil || !strings.Contains(err.Error(), "invalid generation") {
			t.Fatalf("prepare = %+v, %v, want a refusal to advance the invalid newest pointer", result, err)
		}
		reviewFixesFailedOnce(t, f.log.String(), err, "index-partial", west)
	})
	t.Run("failure/disk_low_refuses_download", func(t *testing.T) {
		f := newPartialIndexPrepare(t, nil)
		f.fixture.entry.Raw.Size = math.MaxInt64 - 1
		f.fake.put(objectTestIndexName(), indexReadPrepareIndex(t, f, reviewFixesFault(t, "entry_decode_failure")))
		result, err := f.prepare(t, objectTestBucket)
		if result.Generation != "" || !errors.Is(err, ErrDiskLow) {
			t.Fatalf("prepare = %+v, %v, want disk-low", result, err)
		}
		reviewFixesFailedOnce(t, f.log.String(), err, "index-partial", west)
	})
	t.Run("skipped/prepare/unreadable_generation", func(t *testing.T) {
		f := newPartialIndexPrepare(t, nil)
		f.fake.put(objectTestIndexName(), indexReadPrepareIndex(t, f, reviewFixesFault(t, "unreadable_generation")))
		_, err := f.prepare(t, objectTestBucket)
		reviewFixesOutcomeOnce(t, f.log.String(), err, "index-partial", west)
	})
	for _, fault := range indexReadFaults() {
		t.Run("skipped/prepare_installed_base/unlisted_supplier/"+fault.name, func(t *testing.T) {
			f := newPartialIndexPrepare(t, nil)
			if result, err := f.prepare(t, objectTestBucket); err != nil || result.Generation != objectTestGeneration {
				t.Fatalf("first prepare = %+v, %v, want %s installed", result, err, objectTestGeneration)
			}
			f.fake.put(objectTestIndexName(), indexReadPrepareIndex(t, f, fault))
			f.log.Reset()
			_, err := f.prepare(t, objectTestBucket)
			reviewFixesOutcomeOnce(t, f.log.String(), err, "index-partial", west)
		})
	}
}

// TestReviewFixesFailedPrepareKeepsCauseLine fails if the error of a prepare that
// fails after a partial read of central's index loses the cause of that read, its
// cause class or ErrIndexPartial, or if the cause is not on a line of its own apart
// from the typed reason.
func TestReviewFixesFailedPrepareKeepsCauseLine(t *testing.T) {
	object := "gs://" + partialIndexCentralBucket + "/" + objectTestIndexName()
	typed := partialIndexLine(partialIndexCentralBucket, objectTestIndexName())
	refused := func(err error) bool {
		var api *googleapi.Error
		return errors.As(err, &api) && api.Code == http.StatusForbidden
	}
	for _, tc := range []struct {
		kind, cause string
		class       func(error) bool
	}{
		{"engine_hash_mismatch", partialIndexOtherEngine, func(err error) bool { return errors.Is(err, ErrObjectIntegrity) }},
		{"truncated_body", "fixture refuses the resumed index read", refused},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			kind := partialIndexKindNamed(t, tc.kind, objectTestEngineHash, objectTestRepositoryID, objectTestOtherGeneration)
			f := newPartialIndexPrepare(t, func(w http.ResponseWriter, r *http.Request) { servePartialIndex(w, r, kind) })
			f.fake.putJSON(objectTestIndexName(), Index{Engine: f.fixture.engine})
			result, err := f.prepare(t, objectTestBucket, partialIndexCentralBucket)
			if result.Generation != "" || err == nil {
				t.Fatalf("prepare = %+v, %v, want a failure", result, err)
			}
			if !errors.Is(err, ErrIndexPartial) || !tc.class(err) || errors.Is(err, ErrBaseMissing) {
				t.Errorf("failed prepare = %v, want ErrIndexPartial and the class of the index read's cause, not base-missing", err)
			}
			lines := strings.Split(err.Error(), "\n")
			if !slices.ContainsFunc(lines, func(line string) bool {
				return line != typed && !strings.Contains(line, "index-partial") && strings.Contains(line, object) && strings.Contains(line, tc.cause)
			}) {
				t.Errorf("no error line apart from the typed reason holds the cause naming %s and %q:\n%s", object, tc.cause, err)
			}
		})
	}
}

// TestReviewFixesRecheckReportsOtherEntrySkip fails if a download recheck that reads
// the index for one required generation skips a malformed entry of another generation
// and the command reports no typed index-partial line for that index, reports it more
// than once or with other text, or if the recheck refuses the required generation,
// whose entry parsed. The rechecks are prepare's download recheck and Fetch's check of
// an installed base's supplier.
func TestReviewFixesRecheckReportsOtherEntrySkip(t *testing.T) {
	west := partialIndexLine(objectTestBucket, objectTestIndexName())
	for _, name := range reviewFixesOtherGenerationFaults {
		t.Run("prepare/"+name, func(t *testing.T) {
			f := newPartialIndexPrepare(t, nil)
			body := indexReadPrepareIndex(t, f, reviewFixesFault(t, name))
			partialIndexSwapOnDownload(f.fake, f.fixture.entry, func() { f.fake.put(objectTestIndexName(), body) })
			result, err := f.prepare(t, objectTestBucket)
			if err != nil || result.Generation != objectTestGeneration {
				t.Errorf("prepare = %+v, %v, want %s installed", result, err, objectTestGeneration)
			}
			reviewFixesReasonOnce(t, reviewFixesLines(f.log.String(), err), "index-partial", west)
		})
		t.Run("fetch_installed_supplier/"+name, func(t *testing.T) {
			f := newPartialIndexFetch(t)
			f.installFromSupplier(t)
			f.fake.put(objectTestIndexName(), indexReadPrepareIndex(t, partialIndexPrepareFixture{fixture: f.fixture}, reviewFixesFault(t, name)))
			f.c.Buckets = BucketPair{"mirror": partialIndexMirrorBucket}
			f.log.Reset()
			result, err := f.fetch(t)
			if err != nil || result.Generation != objectTestGeneration {
				t.Errorf("Fetch from the mirror = %+v, %v, want the installed generation %s", result, err, objectTestGeneration)
			}
			reviewFixesReasonOnce(t, reviewFixesLines(f.log.String(), err), "index-partial", west)
		})
	}
}

// TestReviewFixesParentCandidatesReportPartialRead fails if ReadParentCandidates skips
// a malformed entry, or an entry whose raw database size is not valid, or reads an
// index only partly, and returns no error that matches ErrIndexPartial and holds
// exactly one line equal to the typed reason naming the index object, or if it drops
// the entries and withdrawals that parsed or keeps the entry it skipped.
func TestReviewFixesParentCandidatesReportPartialRead(t *testing.T) {
	for _, fault := range indexReadFaults() {
		t.Run("skipped_entry/"+fault.name, func(t *testing.T) {
			f := newPartialIndexPrepare(t, nil)
			f.fake.put(objectTestIndexName(), indexReadPrepareIndex(t, f, fault))
			index, err := f.c.Objects.ReadParentCandidates(t.Context(), objectTestBucket, objectTestRepo, objectTestRepositoryID, f.fixture.engine.Hash)
			if !errors.Is(err, ErrIndexPartial) {
				t.Errorf("ReadParentCandidates = %v, want an error that matches ErrIndexPartial", err)
			}
			reviewFixesReasonOnce(t, reviewFixesLines("", err), "index-partial", partialIndexLine(objectTestBucket, objectTestIndexName()))
			if len(index.Entries) != 1 || index.Entries[0].Generation != objectTestGeneration {
				t.Errorf("ReadParentCandidates kept %+v, want only the parsed entry %s", index.Entries, objectTestGeneration)
			}
		})
	}
	t.Run("partly_read_body", func(t *testing.T) {
		kind := partialIndexKindNamed(t, "truncated_body", objectTestEngineHash, objectTestRepositoryID, objectTestGeneration)
		f := newPartialIndexPrepare(t, func(w http.ResponseWriter, r *http.Request) { servePartialIndex(w, r, kind) })
		index, err := f.c.Objects.ReadParentCandidates(t.Context(), partialIndexCentralBucket, objectTestRepo, objectTestRepositoryID, f.fixture.engine.Hash)
		if !errors.Is(err, ErrIndexPartial) {
			t.Errorf("ReadParentCandidates = %v, want an error that matches ErrIndexPartial", err)
		}
		reviewFixesReasonOnce(t, reviewFixesLines("", err), "index-partial", partialIndexLine(partialIndexCentralBucket, objectTestIndexName()))
		if !slices.Contains(index.Withdrawn, objectTestGeneration) {
			t.Errorf("ReadParentCandidates kept withdrawals %v, want the parsed withdrawal of %s", index.Withdrawn, objectTestGeneration)
		}
	})
	t.Run("skipped_entry/zero_raw_size", func(t *testing.T) {
		fake, store := newObjectTestStore(t)
		fixture := seedObjectTestGeneration(t, fake)
		fixture.entry.Raw.Size = 0
		prepareFixtureIndex(t, fake, fixture, fixture.entry)
		index, err := store.ReadParentCandidates(t.Context(), objectTestBucket, objectTestRepo, objectTestRepositoryID, fixture.engine.Hash)
		if !errors.Is(err, ErrIndexPartial) {
			t.Errorf("ReadParentCandidates = %v, want an error that matches ErrIndexPartial", err)
		}
		reviewFixesReasonOnce(t, reviewFixesLines("", err), "index-partial", partialIndexLine(objectTestBucket, objectTestIndexName()))
		if len(index.Entries) != 0 {
			t.Errorf("ReadParentCandidates kept %+v, want no entry: its raw database size is zero", index.Entries)
		}
	})
}

// TestReviewFixesNoBodyIsUnreadable fails if an index whose read delivered no body
// bytes (the response omitted the object generation, the body was empty, or the
// connection ended before the first byte) is reported as index-partial, if ready does
// not fail with exactly one line equal to the index-unreadable reason naming that
// index object, or if prepare stops naming that index or stops installing the other
// bucket's base.
func TestReviewFixesNoBodyIsUnreadable(t *testing.T) {
	for _, mode := range reviewFixesNoBodyModes {
		t.Run("ready/"+mode, func(t *testing.T) {
			out, err := reviewFixesReadyServing(t, func(body []byte) func(http.ResponseWriter, *http.Request) {
				return reviewFixesNoBody(mode, body)
			})
			if err == nil {
				t.Errorf("Ready passed although central's index delivered no body bytes\n%s", strings.Join(out, "\n"))
			}
			lines := gateWithdrawalAllLines(out, err)
			reviewFixesReasonOnce(t, lines, "index-unreadable", "index-unreadable: "+gateWithdrawalObject("central"))
			if slices.ContainsFunc(lines, func(line string) bool { return strings.Contains(line, "index-partial") }) {
				t.Errorf("Ready reported a partial read of an index that delivered no body bytes:\n%s", strings.Join(lines, "\n"))
			}
		})
		t.Run("prepare/"+mode, func(t *testing.T) {
			f := newPartialIndexPrepare(t, reviewFixesNoBody(mode, []byte(`{"entries":[],"withdrawn":[],"retired":[]}`)))
			result, err := f.prepare(t, objectTestBucket, partialIndexCentralBucket)
			if err != nil || result.Generation != objectTestGeneration {
				t.Errorf("prepare = %+v, %v, want west's generation %s", result, err, objectTestGeneration)
			}
			lines := reviewFixesLines(f.log.String(), err)
			if slices.ContainsFunc(lines, func(line string) bool { return strings.Contains(line, "index-partial") }) {
				t.Errorf("prepare reported a partial read of an index that delivered no body bytes:\n%s", strings.Join(lines, "\n"))
			}
			object := "gs://" + partialIndexCentralBucket + "/" + objectTestIndexName()
			if !slices.ContainsFunc(lines, func(line string) bool { return strings.Contains(line, object) }) {
				t.Errorf("no line names the unreadable index %s:\n%s", object, strings.Join(lines, "\n"))
			}
		})
	}
}

// TestReviewFixesReadyReasonLineControl fails if Ready, after a refused read of
// central's index, does not fail with exactly one line equal to the index-unreadable
// reason naming that index object or adds other text to that reason, or if Ready,
// after a read of central's index that delivered its first bytes and then broke off,
// reports the index as unreadable or does not give exactly one line equal to the
// index-partial reason.
func TestReviewFixesReadyReasonLineControl(t *testing.T) {
	t.Run("refused_index_read", func(t *testing.T) {
		out, err := reviewFixesReadyServing(t, func([]byte) func(http.ResponseWriter, *http.Request) {
			return func(w http.ResponseWriter, _ *http.Request) {
				storageTestHTTPError(w, http.StatusForbidden, "storage permission denied")
			}
		})
		if err == nil {
			t.Errorf("Ready passed although the read of central's index was refused\n%s", strings.Join(out, "\n"))
		}
		reviewFixesReasonOnce(t, gateWithdrawalAllLines(out, err), "index-unreadable", "index-unreadable: "+gateWithdrawalObject("central"))
	})
	t.Run("cut_after_first_bytes", func(t *testing.T) {
		out, err := reviewFixesReadyServing(t, func(body []byte) func(http.ResponseWriter, *http.Request) {
			return reviewFixesNoBody("cut_after_first_bytes", body)
		})
		if err == nil {
			t.Errorf("Ready passed although the read of central's index broke off\n%s", strings.Join(out, "\n"))
		}
		lines := gateWithdrawalAllLines(out, err)
		reviewFixesReasonOnce(t, lines, "index-partial", "index-partial: "+gateWithdrawalObject("central"))
		if slices.ContainsFunc(lines, func(line string) bool { return strings.Contains(line, "index-unreadable") }) {
			t.Errorf("Ready reported an index whose first bytes it read as unreadable:\n%s", strings.Join(lines, "\n"))
		}
	})
}

// TestReviewFixesPrepareSuccessLineControl fails if a prepare that installs a base
// after a partial index read does not print exactly one line equal to the typed reason
// naming that index object, or prints the reason with other text. The selection read
// skips a malformed entry of west's index, or reads central's index only partly.
func TestReviewFixesPrepareSuccessLineControl(t *testing.T) {
	t.Run("selection_skipped_entry", func(t *testing.T) {
		f := newPartialIndexPrepare(t, nil)
		f.fake.put(objectTestIndexName(), indexReadPrepareIndex(t, f, reviewFixesFault(t, "entry_decode_failure")))
		result, err := f.prepare(t, objectTestBucket)
		if err != nil || result.Generation != objectTestGeneration {
			t.Errorf("prepare = %+v, %v, want %s installed", result, err, objectTestGeneration)
		}
		reviewFixesReasonOnce(t, reviewFixesLines(f.log.String(), err), "index-partial", partialIndexLine(objectTestBucket, objectTestIndexName()))
	})
	t.Run("selection_partly_read", func(t *testing.T) {
		kind := partialIndexKindNamed(t, "engine_hash_mismatch", objectTestEngineHash, objectTestRepositoryID, objectTestOtherGeneration)
		f := newPartialIndexPrepare(t, func(w http.ResponseWriter, r *http.Request) { servePartialIndex(w, r, kind) })
		result, err := f.prepare(t, objectTestBucket, partialIndexCentralBucket)
		if err != nil || result.Generation != objectTestGeneration {
			t.Errorf("prepare = %+v, %v, want west's generation %s", result, err, objectTestGeneration)
		}
		reviewFixesReasonOnce(t, reviewFixesLines(f.log.String(), err), "index-partial", partialIndexLine(partialIndexCentralBucket, objectTestIndexName()))
	})
}

// TestReviewFixesParentCandidatesCompleteControl fails if ReadParentCandidates reports
// an error, or drops an entry, for an index whose entries all parse and validate.
func TestReviewFixesParentCandidatesCompleteControl(t *testing.T) {
	t.Run("complete_index", func(t *testing.T) {
		f := newPartialIndexPrepare(t, nil)
		f.fake.put(objectTestIndexName(), indexReadPrepareIndex(t, f, indexReadFault{name: "none", apply: func(_ *testing.T, body []byte, _ string, _ int64) []byte { return body }}))
		index, err := f.c.Objects.ReadParentCandidates(t.Context(), objectTestBucket, objectTestRepo, objectTestRepositoryID, f.fixture.engine.Hash)
		if err != nil || len(index.Entries) != 2 {
			t.Errorf("ReadParentCandidates = %d entries, %v, want 2 entries and no error", len(index.Entries), err)
		}
	})
	t.Run("valid_raw_size", func(t *testing.T) {
		fake, store := newObjectTestStore(t)
		fixture := seedObjectTestGeneration(t, fake)
		prepareFixtureIndex(t, fake, fixture, fixture.entry)
		index, err := store.ReadParentCandidates(t.Context(), objectTestBucket, objectTestRepo, objectTestRepositoryID, fixture.engine.Hash)
		if err != nil || len(index.Entries) != 1 {
			t.Errorf("ReadParentCandidates = %d entries, %v, want 1 entry and no error", len(index.Entries), err)
		}
	})
}
