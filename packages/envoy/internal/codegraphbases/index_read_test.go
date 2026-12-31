package codegraphbases

import (
	"bytes"
	jsonv2 "encoding/json/v2"
	"errors"
	"math"
	"net/http"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const indexReadAbsentGeneration = "00000000-0000-4000-8000-000000000099"

type indexReadFault struct {
	name     string
	installs bool
	apply    func(t *testing.T, body []byte, generation string, repositoryID int64) []byte
}

func indexReadEntryReplace(t *testing.T, body []byte, generation, old, replacement string) []byte {
	t.Helper()
	at := bytes.Index(body, []byte(`"generation":`+strconv.Quote(generation)))
	if at < 0 {
		t.Fatalf("index holds no entry for generation %s: %s", generation, body)
	}
	start := bytes.LastIndexByte(body[:at], '{')
	if start < 0 {
		t.Fatalf("entry for generation %s has no opening brace: %s", generation, body)
	}
	offset := bytes.Index(body[start:], []byte(old))
	if offset < 0 {
		t.Fatalf("entry for generation %s holds no %s: %s", generation, old, body)
	}
	at = start + offset
	return slices.Concat(body[:at], []byte(replacement), body[at+len(old):])
}

func indexReadFaults() []indexReadFault {
	return []indexReadFault{
		{name: "entry_decode_failure", installs: true, apply: func(t *testing.T, body []byte, generation string, _ int64) []byte {
			return indexReadEntryReplace(t, body, generation, `"kind":"full"`, `"kind":12`)
		}},
		{name: "wrong_repository_id", installs: true, apply: func(t *testing.T, body []byte, generation string, repositoryID int64) []byte {
			id := strconv.FormatInt(repositoryID, 10)
			return indexReadEntryReplace(t, body, generation, `"repositoryId":`+id, `"repositoryId":`+strconv.FormatInt(repositoryID+1, 10))
		}},
		{name: "missing_withdrawn_member", installs: true, apply: func(t *testing.T, body []byte, generation string, _ int64) []byte {
			return indexReadEntryReplace(t, body, generation, `,"withdrawn":false`, ``)
		}},
		{name: "null_generation", installs: true, apply: func(t *testing.T, body []byte, generation string, _ int64) []byte {
			return indexReadEntryReplace(t, body, generation, `"generation":`+strconv.Quote(generation), `"generation":null`)
		}},
		{name: "unreadable_generation", apply: func(t *testing.T, body []byte, generation string, _ int64) []byte {
			body = indexReadEntryReplace(t, body, generation, `"kind":"full"`, `"kind":12`)
			return indexReadEntryReplace(t, body, generation, `"generation":`+strconv.Quote(generation), `"generation":12`)
		}},
	}
}

func indexReadOnce(t *testing.T, lines []string, typed string) {
	t.Helper()
	count := 0
	for _, line := range lines {
		switch {
		case line == typed:
			count++
		case strings.Contains(line, "index-partial"):
			t.Errorf("line %q is not exactly the typed reason %q", line, typed)
		}
	}
	if count != 1 {
		t.Errorf("gave %d lines %q, want exactly 1 for one partly read index object in one command:\n%s", count, typed, strings.Join(lines, "\n"))
	}
}

func indexReadNoReason(t *testing.T, lines []string) {
	t.Helper()
	for _, line := range lines {
		if strings.Contains(line, "index-partial") || strings.Contains(line, "index-unreadable") {
			t.Errorf("complete index reads gave the reason %q:\n%s", line, strings.Join(lines, "\n"))
		}
	}
}

func indexReadReadyGeneration(lines []string, region string) string {
	for _, line := range lines {
		if rest, ok := strings.CutPrefix(line, gateWithdrawalPrefix(region)+"ready "); ok {
			for field := range strings.FieldsSeq(rest) {
				if generation, ok := strings.CutPrefix(field, "generation="); ok {
					return generation
				}
			}
		}
	}
	return ""
}

func indexReadPrepareIndex(t *testing.T, f partialIndexPrepareFixture, fault indexReadFault) []byte {
	t.Helper()
	good := f.fixture.entry
	good.Run, good.RunSequence, good.Kind = "fixture", 1, "full"
	good.Created = time.Now().UTC()
	good.PublishedAt = good.Created
	other := good
	other.Generation, other.RunSequence = objectTestOtherGeneration, 2
	other.Created = good.Created.Add(time.Second)
	other.PublishedAt = other.Created
	other.Manifest.Object = objectTestGenerationPrefix(objectTestOtherGeneration) + "manifest.json"
	other.Database.Object = objectTestGenerationPrefix(objectTestOtherGeneration) + "codegraph.db.zst"
	body, err := jsonv2.Marshal(Index{Engine: f.fixture.engine, Entries: []Entry{good, other}, Withdrawn: []string{}, Retired: []RetiredEntry{}}, jsonv2.Deterministic(true))
	if err != nil {
		t.Fatal(err)
	}
	return fault.apply(t, body, objectTestOtherGeneration, objectTestRepositoryID)
}

func indexReadMarksIndex(t *testing.T, engine Engine, fault *indexReadFault) []byte {
	t.Helper()
	entry := func(generation string, sequence int64) Entry {
		prefix := "v1/" + lifecycleRepo + "/repositories/123456789/engines/" + engine.Hash + "/generations/" + generation + "/"
		created := time.Now().UTC().Add(time.Duration(sequence) * time.Second)
		return Entry{
			RepositoryID: objectTestRepositoryID, Generation: generation, Commit: objectTestCommit, Tree: objectTestTree,
			Created: created, PublishedAt: created, Run: "fixture", RunSequence: sequence, Kind: "full",
			Manifest: ObjectRef{Object: prefix + "manifest.json", ObjectGeneration: 1, Size: 1, SHA256: engine.Hash},
			Database: ObjectRef{Object: prefix + "codegraph.db.zst", ObjectGeneration: 2, Size: 1, SHA256: engine.Hash},
			Raw:      Digest{Size: 1, SHA256: engine.Hash},
		}
	}
	index := Index{
		Engine:    engine,
		Entries:   []Entry{entry(lifecycleGeneration, 1), entry(lifecycleOtherGeneration, 2)},
		Withdrawn: []string{indexReadAbsentGeneration},
		Retired:   []RetiredEntry{},
	}
	body, err := jsonv2.Marshal(index, jsonv2.Deterministic(true))
	if err != nil {
		t.Fatal(err)
	}
	if fault != nil {
		body = fault.apply(t, body, lifecycleOtherGeneration, objectTestRepositoryID)
	}
	return body
}

func indexReadMarks(t *testing.T, fault *indexReadFault) (log, repoDir, typed string, err error) {
	t.Helper()
	identity := prepareContractIdentity(1000)
	engine := identity.index.Hash
	indexObject := "v1/" + lifecycleRepo + "/repositories/123456789/engines/" + engine + "/index.json"
	root := t.TempDir()
	marksInstalledBase(t, root, identity, lifecycleRepo, lifecycleGeneration, "fixture-west", objectTestRepositoryID)
	body := indexReadMarksIndex(t, identity.index, fault)
	client := marksFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/storage/v1/b/fixture-west/o/"+indexObject {
			t.Errorf("unexpected request %s", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		servePartialIndex(w, r, partialIndexKind{name: "west", body: body})
	})
	var out bytes.Buffer
	c := Consumer{Root: root, Objects: Store{Client: client}, Log: &out}
	err = c.Marks(t.Context())
	return out.String(), filepath.Join(root, engine, lifecycleRepo), partialIndexLine("fixture-west", indexObject), err
}

// TestIndexReadSkippedEntryIsPartial fails if a consumer read that skips a malformed
// index entry beside entries that parse gives no typed index-partial line naming that
// index object, gives the line more than once in one command (prepare's marks read,
// its selection read and its download recheck each read the index), leaves the line
// out of a failed prepare's error, lets ready pass, or stops applying the entries and
// withdrawals that parsed.
func TestIndexReadSkippedEntryIsPartial(t *testing.T) {
	for _, fault := range indexReadFaults() {
		t.Run("ready/"+fault.name, func(t *testing.T) {
			fixture := gateWithdrawalFixture(t)
			fixture.index(t, gateBuckets["central"], gateRepo, gateWithdrawalIndex(t, fixture, gateBuckets["central"], nil, gateGeneration, gateNewer))
			key := gateWithdrawalIndexKey("central")
			fixture.objects[key] = fault.apply(t, fixture.objects[key], gateNewer, gateRepositoryIDs[gateRepo])
			fixture.index(t, gateBuckets["west"], gateRepo, gateWithdrawalIndex(t, fixture, gateBuckets["west"], nil, gateGeneration, gateNewer))
			out, err := gateWithdrawalReady(t, fixture, nil)
			if err == nil {
				t.Errorf("Ready passed although it skipped a malformed entry of central's index\n%s", strings.Join(out, "\n"))
			}
			indexReadOnce(t, gateWithdrawalAllLines(out, err), "index-partial: "+gateWithdrawalObject("central"))
			checkGateLine(t, out, gateWithdrawalPrefix("west")+"ready", "generation="+gateNewer)
			if got := indexReadReadyGeneration(out, "central"); got == gateNewer {
				t.Errorf("central reported its malformed entry %s ready:\n%s", gateNewer, strings.Join(out, "\n"))
			}
		})
		t.Run("prepare/"+fault.name, func(t *testing.T) {
			f := newPartialIndexPrepare(t, nil)
			f.fake.put(objectTestIndexName(), indexReadPrepareIndex(t, f, fault))
			result, err := f.prepare(t, objectTestBucket)
			typed := partialIndexLine(objectTestBucket, objectTestIndexName())
			indexReadOnce(t, strings.Split(f.log.String(), "\n"), typed)
			if err != nil && !strings.Contains(err.Error(), typed) {
				t.Errorf("failed prepare returned %v, want an error holding %q", err, typed)
			}
			if fault.installs && (err != nil || result.Generation != objectTestGeneration) {
				t.Errorf("prepare = %+v, %v, want the parsed entry %s installed", result, err, objectTestGeneration)
			}
		})
		for _, supplier := range []string{"listed_supplier", "unlisted_supplier"} {
			t.Run("prepare_installed_base/"+supplier+"/"+fault.name, func(t *testing.T) {
				f := newPartialIndexPrepare(t, nil)
				if supplier == "listed_supplier" {
					f.c.Buckets = BucketPair{"west": objectTestBucket}
				}
				if result, err := f.prepare(t, objectTestBucket); err != nil || result.Generation != objectTestGeneration {
					t.Fatalf("first prepare = %+v, %v, want %s installed", result, err, objectTestGeneration)
				}
				f.fake.put(objectTestIndexName(), indexReadPrepareIndex(t, f, fault))
				f.log.Reset()
				result, err := f.prepare(t, objectTestBucket)
				typed := partialIndexLine(objectTestBucket, objectTestIndexName())
				indexReadOnce(t, strings.Split(f.log.String(), "\n"), typed)
				switch {
				case supplier == "listed_supplier" && (err != nil || result.Generation != objectTestGeneration):
					t.Errorf("prepare with an installed base = %+v, %v, want %s", result, err, objectTestGeneration)
				case err != nil && !strings.Contains(err.Error(), typed):
					t.Errorf("failed prepare returned %v, want an error holding %q", err, typed)
				}
			})
		}
		t.Run("marks/"+fault.name, func(t *testing.T) {
			log, repoDir, typed, err := indexReadMarks(t, &fault)
			if err != nil {
				t.Errorf("marks returned %v", err)
			}
			indexReadOnce(t, strings.Split(log, "\n"), typed)
			assertPartialIndexTombstones(t, repoDir, indexReadAbsentGeneration, true)
			assertPartialIndexTombstones(t, repoDir, lifecycleGeneration, false)
		})
	}
}

// TestIndexReadReadyReadsEachIndexOnce fails if Ready reads an index more than once,
// because its withdrawals and its entries can then come from different versions of
// the index and give an answer that one read of neither version gives: here the
// second read of central's index withdraws a generation or holds a malformed entry.
func TestIndexReadReadyReadsEachIndexOnce(t *testing.T) {
	for _, change := range []string{"withdrawal_list", "entry_withdrawn", "entry_skipped"} {
		t.Run(change, func(t *testing.T) {
			fixture := gateWithdrawalFixture(t)
			central := gateBuckets["central"]
			key := gateWithdrawalIndexKey("central")
			newer := gateWithdrawalIndex(t, fixture, central, nil, gateGeneration, gateNewer)
			switch change {
			case "withdrawal_list":
				newer.Withdrawn = []string{gateNewer}
			case "entry_withdrawn":
				newer.Entries[1].Withdrawn = true
			}
			fixture.index(t, central, gateRepo, newer)
			second := slices.Clone(fixture.objects[key])
			if change == "entry_skipped" {
				second = indexReadEntryReplace(t, second, gateNewer, `"kind":"full"`, `"kind":12`)
			}
			fixture.index(t, central, gateRepo, gateWithdrawalIndex(t, fixture, central, nil, gateGeneration, gateNewer))
			fixture.index(t, gateBuckets["west"], gateRepo, gateWithdrawalIndex(t, fixture, gateBuckets["west"], nil, gateGeneration, gateNewer))
			var reads atomic.Int32
			wrap := func(next http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if gateWithdrawalIndexRead(r, key) && reads.Add(1) > 1 {
						w.Header().Set("Content-Type", "application/json")
						w.Header().Set("X-Goog-Generation", "2")
						w.Header().Set("Content-Length", strconv.Itoa(len(second)))
						_, _ = w.Write(second)
						return
					}
					next.ServeHTTP(w, r)
				})
			}
			out, err := gateWithdrawalReady(t, fixture, wrap)
			lines := gateWithdrawalAllLines(out, err)
			if n := reads.Load(); n != 1 {
				t.Errorf("Ready read central's index %d times, want 1", n)
			}
			typed := "index-partial: " + gateWithdrawalObject("central")
			switch {
			case err == nil:
				indexReadNoReason(t, lines)
				west, central := indexReadReadyGeneration(out, "west"), indexReadReadyGeneration(out, "central")
				if west == "" || west != central {
					t.Errorf("Ready gave west generation %q and central generation %q, want the one answer of one read of central's index:\n%s", west, central, strings.Join(out, "\n"))
				}
			case change == "entry_skipped" && slices.Contains(lines, typed):
				indexReadOnce(t, lines, typed)
			default:
				t.Errorf("Ready = %v, want the answer of one read of either version of central's index:\n%s", err, strings.Join(out, "\n"))
			}
		})
	}
}

// TestIndexReadPrepareFailureHoldsTypedReason fails if prepare fails after a partial
// read of an index (an entry skipped as malformed, or a body that is read only partly)
// and its error does not hold the typed line naming that index object, or if prepare
// logs that line more than once. The partial read is in the download recheck, or in the
// selection read before an installed base fails to register or before low disk refuses
// the download.
func TestIndexReadPrepareFailureHoldsTypedReason(t *testing.T) {
	typed := partialIndexLine(objectTestBucket, objectTestIndexName())
	faults := indexReadFaults()
	decodeFailure := faults[slices.IndexFunc(faults, func(fault indexReadFault) bool { return fault.name == "entry_decode_failure" })]
	for _, change := range []string{"skipped_entry", "partly_read_body"} {
		t.Run(change, func(t *testing.T) {
			f := newPartialIndexPrepare(t, nil)
			body := partialIndexKindNamed(t, "engine_hash_mismatch", objectTestEngineHash, objectTestRepositoryID, objectTestOtherGeneration).body
			if change == "skipped_entry" {
				body = indexReadPrepareIndex(t, f, faults[slices.IndexFunc(faults, func(fault indexReadFault) bool { return fault.name == "unreadable_generation" })])
			}
			partialIndexSwapOnDownload(f.fake, f.fixture.entry, func() { f.fake.put(objectTestIndexName(), body) })
			result, err := f.prepare(t, objectTestBucket)
			if result.Generation != "" || err == nil {
				t.Fatalf("prepare = %+v, %v, want a refusal after the partial recheck of the index", result, err)
			}
			if !strings.Contains(err.Error(), typed) {
				t.Errorf("failed prepare returned %v, want an error holding %q", err, typed)
			}
			indexReadOnce(t, strings.Split(f.log.String(), "\n"), typed)
		})
	}
	t.Run("installed_base_fails_to_register", func(t *testing.T) {
		f := newPartialIndexPrepare(t, nil)
		f.c.Buckets = BucketPair{"west": objectTestBucket}
		if result, err := f.prepare(t, objectTestBucket); err != nil || result.Generation != objectTestGeneration {
			t.Fatalf("first prepare = %+v, %v, want %s installed", result, err, objectTestGeneration)
		}
		f.fake.put(objectTestIndexName(), indexReadPrepareIndex(t, f, decodeFailure))
		lifecycleWrite(t, filepath.Join(f.repoDir, "newest"), "not-a-generation\n")
		f.log.Reset()
		result, err := f.prepare(t, objectTestBucket)
		if result.Generation != "" || err == nil || !strings.Contains(err.Error(), "invalid generation") {
			t.Fatalf("prepare = %+v, %v, want a refusal to advance the invalid newest pointer", result, err)
		}
		if !strings.Contains(err.Error(), typed) {
			t.Errorf("failed prepare returned %v, want an error holding %q", err, typed)
		}
		indexReadOnce(t, strings.Split(f.log.String(), "\n"), typed)
	})
	t.Run("disk_low_refuses_download", func(t *testing.T) {
		f := newPartialIndexPrepare(t, nil)
		f.fixture.entry.Raw.Size = math.MaxInt64 - 1
		f.fake.put(objectTestIndexName(), indexReadPrepareIndex(t, f, decodeFailure))
		result, err := f.prepare(t, objectTestBucket)
		if result.Generation != "" || !errors.Is(err, ErrDiskLow) {
			t.Fatalf("prepare = %+v, %v, want disk-low", result, err)
		}
		if !strings.Contains(err.Error(), typed) {
			t.Errorf("failed prepare returned %v, want an error holding %q", err, typed)
		}
		indexReadOnce(t, strings.Split(f.log.String(), "\n"), typed)
	})
}

// TestIndexReadCompleteReadGivesNoReason fails if a consumer reports a partial or
// unreadable index after reads in which every entry parsed, or stops applying the
// withdrawals and entries of those reads.
func TestIndexReadCompleteReadGivesNoReason(t *testing.T) {
	t.Run("ready", func(t *testing.T) {
		fixture := gateWithdrawalFixture(t)
		for _, region := range []string{"central", "west"} {
			fixture.index(t, gateBuckets[region], gateRepo, gateWithdrawalIndex(t, fixture, gateBuckets[region], nil, gateGeneration, gateNewer))
		}
		out, err := gateWithdrawalReady(t, fixture, nil)
		if err != nil {
			t.Errorf("Ready = %v, want both buckets ready", err)
		}
		indexReadNoReason(t, gateWithdrawalAllLines(out, err))
		checkGateLine(t, out, gateWithdrawalPrefix("west")+"ready", "generation="+gateNewer)
		checkGateLine(t, out, gateWithdrawalPrefix("central")+"ready", "generation="+gateNewer)
	})
	t.Run("prepare_installed_base", func(t *testing.T) {
		f := newPartialIndexPrepare(t, nil)
		for range 2 {
			if result, err := f.prepare(t, objectTestBucket); err != nil || result.Generation != objectTestGeneration {
				t.Fatalf("prepare = %+v, %v, want %s", result, err, objectTestGeneration)
			}
		}
		indexReadNoReason(t, strings.Split(f.log.String(), "\n"))
	})
	t.Run("marks", func(t *testing.T) {
		log, repoDir, _, err := indexReadMarks(t, nil)
		if err != nil {
			t.Errorf("marks returned %v", err)
		}
		indexReadNoReason(t, strings.Split(log, "\n"))
		assertPartialIndexTombstones(t, repoDir, indexReadAbsentGeneration, true)
		assertPartialIndexTombstones(t, repoDir, lifecycleGeneration, false)
	})
}
