package codegraphbases

import (
	"bytes"
	jsonv2 "encoding/json/v2"
	"errors"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"google.golang.org/api/googleapi"
)

const (
	withheldMarker       = "q7xWithheldMarker"
	withheldPath         = "src/private/" + withheldMarker + ".ts"
	withheldContinuation = "q7xContinuationLine"
	withheldCutCause     = "storage: partial request not satisfied"
)

var withheldEngineHash = regexp.MustCompile(`"engine":\{"hash":"[0-9a-f]{64}"`)

type withheldFault struct {
	name  string
	entry bool
	apply func(t *testing.T, body []byte, generation string) []byte
}

func withheldMemberPair() string {
	return strconv.Quote(withheldPath) + ":1," + strconv.Quote(strings.ToUpper(withheldPath)) + ":2,"
}

func withheldReplaceOnce(t *testing.T, body []byte, old, replacement string) []byte {
	t.Helper()
	if !bytes.Contains(body, []byte(old)) {
		t.Fatalf("index holds no %s: %s", old, body)
	}
	return bytes.Replace(body, []byte(old), []byte(replacement), 1)
}

func withheldFaults() []withheldFault {
	entryValue := func(member string) func(*testing.T, []byte, string) []byte {
		return func(t *testing.T, body []byte, generation string) []byte {
			return indexReadEntryReplace(t, body, generation, `"`+member+`":"`, `"`+member+`":"`+withheldPath+`","`+member+`Text":"`)
		}
	}
	return []withheldFault{
		{name: "entry_member_pair", entry: true, apply: func(t *testing.T, body []byte, generation string) []byte {
			return indexReadEntryReplace(t, body, generation, `"repositoryId":`, withheldMemberPair()+`"repositoryId":`)
		}},
		{name: "published_at", entry: true, apply: entryValue("publishedAt")},
		{name: "entry_object", entry: true, apply: entryValue("object")},
		{name: "entry_commit", entry: true, apply: entryValue("commit")},
		{name: "index_member_pair", apply: func(t *testing.T, body []byte, _ string) []byte {
			return withheldReplaceOnce(t, body, `"entries":`, withheldMemberPair()+`"entries":`)
		}},
		{name: "engine_hash", apply: func(t *testing.T, body []byte, _ string) []byte {
			at := withheldEngineHash.FindIndex(body)
			if at == nil {
				t.Fatalf("index holds no engine hash: %s", body)
			}
			return slices.Concat(body[:at[0]], []byte(`"engine":{"hash":"`+withheldPath+`"`), body[at[1]:])
		}},
		{name: "engine_release", apply: func(t *testing.T, body []byte, _ string) []byte {
			return withheldReplaceOnce(t, body, `"release":"`, `"release":"`+withheldPath+`","releaseText":"`)
		}},
		{name: "settings_key", apply: func(t *testing.T, body []byte, _ string) []byte {
			at := bytes.Index(body, []byte(`"settings":{`))
			if at < 0 {
				t.Fatalf("index holds no engine settings: %s", body)
			}
			at += len(`"settings":{`)
			planted := strconv.Quote(withheldPath) + ":12"
			if body[at] != '}' {
				planted += ","
			}
			return slices.Concat(body[:at], []byte(planted), body[at:])
		}},
		{name: "retired_generation", apply: func(t *testing.T, body []byte, _ string) []byte {
			return withheldReplaceOnce(t, body, `"retired":[]`, `"retired":[{"generation":"`+withheldPath+`","runSequence":0,"leftAt":"2026-01-01T00:00:00Z"}]`)
		}},
	}
}

func withheldFaultNamed(t *testing.T, name string) withheldFault {
	t.Helper()
	for _, fault := range withheldFaults() {
		if fault.name == name {
			return fault
		}
	}
	t.Fatalf("no planted fault %q", name)
	return withheldFault{}
}

func withheldCheck(t *testing.T, surface, text string) {
	t.Helper()
	if strings.Contains(strings.ToLower(text), strings.ToLower(withheldMarker)) {
		t.Errorf("%s holds the planted text %q:\n%s", surface, withheldMarker, text)
	}
}

func withheldCheckErr(t *testing.T, surface string, err error) {
	t.Helper()
	if err != nil {
		withheldCheck(t, surface, err.Error())
	}
}

func withheldOneLine(t *testing.T, surface string, lines []string, continuation string) {
	t.Helper()
	for _, line := range lines {
		if strings.HasPrefix(line, continuation) {
			t.Errorf("%s: a record's cause continues on a line of its own (%q), so one record spans two lines:\n%s", surface, continuation, strings.Join(lines, "\n"))
		}
		if n := strings.Count(line, withheldCutCause); n > 1 {
			t.Errorf("%s: a line holds the cause %q %d times, want once:\n%s", surface, withheldCutCause, n, line)
		}
	}
}

func withheldCut(w http.ResponseWriter, _ *http.Request, body []byte) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Goog-Generation", "7")
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	_, _ = w.Write(body[:len(body)/2])
	_ = http.NewResponseController(w).Flush()
}

func withheldCutServing(body []byte) func(http.ResponseWriter, *http.Request) {
	return func(w http.ResponseWriter, r *http.Request) { withheldCut(w, r, body) }
}

func withheldReadyFixture(t *testing.T, fault withheldFault) gateStorageFixture {
	t.Helper()
	fixture := gateWithdrawalFixture(t)
	for _, region := range []string{"central", "west"} {
		fixture.index(t, gateBuckets[region], gateRepo, gateWithdrawalIndex(t, fixture, gateBuckets[region], nil, gateGeneration, gateNewer))
	}
	key := gateWithdrawalIndexKey("central")
	fixture.objects[key] = fault.apply(t, fixture.objects[key], gateNewer)
	return fixture
}

func withheldIndexFault(fault withheldFault) indexReadFault {
	return indexReadFault{name: fault.name, apply: func(t *testing.T, body []byte, generation string, _ int64) []byte {
		return fault.apply(t, body, generation)
	}}
}

func withheldEmptyIndex(t *testing.T, engine Engine) []byte {
	t.Helper()
	body, err := jsonv2.Marshal(Index{Engine: engine, Entries: []Entry{}, Withdrawn: []string{}, Retired: []RetiredEntry{}}, jsonv2.Deterministic(true))
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func withheldManifest(t *testing.T, f partialIndexPrepareFixture) (ObjectRef, ObjectRef) {
	t.Helper()
	open := bytes.IndexByte(f.fixture.manifest, '{')
	if open < 0 {
		t.Fatalf("fixture manifest is not a JSON object: %s", f.fixture.manifest)
	}
	body := slices.Concat(f.fixture.manifest[:open+1], []byte(withheldMemberPair()), f.fixture.manifest[open+1:])
	name := objectTestGenerationPrefix(objectTestOtherGeneration) + "manifest.json"
	digest := objectTestDigest(body)
	listed := f.fixture.entry.Manifest
	listed.Object = name
	return listed, ObjectRef{Object: name, ObjectGeneration: f.fake.put(name, body), Size: digest.Size, SHA256: digest.SHA256}
}

func withheldManifestIndex(t *testing.T, f partialIndexPrepareFixture) []byte {
	t.Helper()
	listed, planted := withheldManifest(t, f)
	old, err := jsonv2.Marshal(listed, jsonv2.Deterministic(true))
	if err != nil {
		t.Fatal(err)
	}
	replacement, err := jsonv2.Marshal(planted, jsonv2.Deterministic(true))
	if err != nil {
		t.Fatal(err)
	}
	return indexReadPrepareIndex(t, f, indexReadFault{name: "manifest_member_pair", apply: func(t *testing.T, body []byte, generation string, _ int64) []byte {
		return indexReadEntryReplace(t, body, generation, string(old), string(replacement))
	}})
}

func withheldPrepare(t *testing.T, name string, fails bool) (partialIndexPrepareFixture, Prepared, error) {
	t.Helper()
	f := newPartialIndexPrepare(t, nil)
	if fails {
		f.fixture.entry.Raw.Size = math.MaxInt64 - 1
	}
	order := []string{objectTestBucket}
	west := indexReadPrepareIndex(t, f, indexReadFault{name: "none", apply: func(_ *testing.T, body []byte, _ string, _ int64) []byte { return body }})
	if name == "manifest_member_pair" {
		west = withheldManifestIndex(t, f)
	} else if fault := withheldFaultNamed(t, name); fault.entry {
		west = indexReadPrepareIndex(t, f, withheldIndexFault(fault))
	} else {
		f.central.put(objectTestIndexName(), fault.apply(t, withheldEmptyIndex(t, f.fixture.engine), ""))
		order = append(order, partialIndexCentralBucket)
	}
	f.fake.put(objectTestIndexName(), west)
	result, err := f.prepare(t, order...)
	return f, result, err
}

func withheldMarks(t *testing.T, serve func(http.ResponseWriter, *http.Request, []byte), fault *indexReadFault) (string, error) {
	t.Helper()
	identity := prepareContractIdentity(1000)
	indexObject := "v1/" + lifecycleRepo + "/repositories/123456789/engines/" + identity.index.Hash + "/index.json"
	root := t.TempDir()
	marksInstalledBase(t, root, identity, lifecycleRepo, lifecycleGeneration, "fixture-west", objectTestRepositoryID)
	body := indexReadMarksIndex(t, identity.index, fault)
	client := marksFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/storage/v1/b/fixture-west/o/"+indexObject {
			t.Errorf("unexpected request %s", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		serve(w, r, body)
	})
	var out bytes.Buffer
	c := Consumer{Root: root, Objects: Store{Client: client}, Log: &out}
	err := c.Marks(t.Context())
	return out.String(), err
}

func withheldRefuse(w http.ResponseWriter, _ *http.Request) {
	storageTestHTTPError(w, http.StatusForbidden, "storage refused the read\n"+withheldContinuation)
}

func withheldDenyTombstones(t *testing.T, repoDir string) {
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
		t.Skipf("UNKNOWN: %s stays writable after chmod 0500, so a tombstone write cannot fail here", dir)
	}
}

func withheldWithdrawnIndex(t *testing.T, engine Engine, generation string) Index {
	t.Helper()
	return Index{Engine: engine, Entries: []Entry{}, Withdrawn: []string{generation}, Retired: []RetiredEntry{}}
}

func withheldWithdrawnReason(t *testing.T, surface string, err error, generation string) {
	t.Helper()
	if !errors.Is(err, ErrBaseMissing) || err == nil || !strings.Contains(err.Error(), "generation "+generation+" is withdrawn") {
		t.Errorf("%s = %v, want base-missing that names generation %s as withdrawn", surface, err, generation)
	}
}

// TestOutputWithholdingReady fails if ready prints on stdout, or returns in the error that
// main prints on stderr, text decoded from central's index (ruling 145): member names,
// a time value, an object name, an engine hash or release, a settings key or a retired
// generation planted with a private path.
func TestOutputWithholdingReady(t *testing.T) {
	for _, name := range []string{"entry_member_pair", "published_at", "entry_object", "index_member_pair", "engine_hash", "engine_release", "settings_key", "retired_generation"} {
		t.Run(name, func(t *testing.T) {
			out, err := gateWithdrawalReady(t, withheldReadyFixture(t, withheldFaultNamed(t, name)), nil)
			if err == nil {
				t.Errorf("Ready passed with a malformed index in central\n%s", strings.Join(out, "\n"))
			}
			withheldCheck(t, "ready's stdout", strings.Join(out, "\n"))
			withheldCheckErr(t, "ready's error", err)
		})
	}
}

// TestOutputWithholdingPrepare fails if prepare logs on stderr, or returns in its error,
// text decoded from an index or a manifest, when it installs a base and when it fails.
func TestOutputWithholdingPrepare(t *testing.T) {
	for _, name := range []string{"entry_object", "entry_commit", "manifest_member_pair"} {
		t.Run("installs/"+name, func(t *testing.T) {
			f, result, err := withheldPrepare(t, name, false)
			if err != nil || result.Generation != objectTestGeneration {
				t.Errorf("prepare = %+v, %v, want %s installed", result, err, objectTestGeneration)
			}
			withheldCheck(t, "prepare's stderr", f.log.String())
			withheldCheckErr(t, "prepare's error", err)
		})
	}
	for _, name := range []string{"entry_member_pair", "published_at", "entry_object", "entry_commit", "index_member_pair", "engine_hash", "settings_key", "retired_generation", "manifest_member_pair"} {
		t.Run("fails/"+name, func(t *testing.T) {
			f, result, err := withheldPrepare(t, name, true)
			if err == nil || result.Generation != "" {
				t.Errorf("prepare = %+v, %v, want a failure", result, err)
			}
			withheldCheck(t, "prepare's stderr", f.log.String())
			withheldCheckErr(t, "prepare's error", err)
		})
	}
}

// TestOutputWithholdingMarks fails if marks logs, or returns, text decoded from an index
// it read only partly.
func TestOutputWithholdingMarks(t *testing.T) {
	for _, name := range []string{"index_member_pair", "engine_hash", "settings_key", "retired_generation"} {
		t.Run(name, func(t *testing.T) {
			fault := withheldIndexFault(withheldFaultNamed(t, name))
			log, err := withheldMarks(t, func(w http.ResponseWriter, r *http.Request, body []byte) {
				servePartialIndex(w, r, partialIndexKind{name: name, body: body})
			}, &fault)
			withheldCheck(t, "marks' log", log)
			withheldCheckErr(t, "marks' error", err)
		})
	}
}

// TestOutputWithholdingLibraryErrors fails if an error that the store library returns to
// a caller (s4's builder, s5, the CLI) holds text decoded from an index or a manifest.
func TestOutputWithholdingLibraryErrors(t *testing.T) {
	for _, name := range []string{"entry_member_pair", "published_at", "index_member_pair", "engine_hash"} {
		t.Run("read_parent_candidates/"+name, func(t *testing.T) {
			f := newPartialIndexPrepare(t, nil)
			fault := withheldFaultNamed(t, name)
			var body []byte
			if fault.entry {
				body = indexReadPrepareIndex(t, f, withheldIndexFault(fault))
			} else {
				body = fault.apply(t, withheldEmptyIndex(t, f.fixture.engine), "")
			}
			f.fake.put(objectTestIndexName(), body)
			_, err := f.c.Objects.ReadParentCandidates(t.Context(), objectTestBucket, objectTestRepo, objectTestRepositoryID, f.fixture.engine.Hash)
			if !errors.Is(err, ErrIndexPartial) {
				t.Errorf("ReadParentCandidates = %v, want ErrIndexPartial", err)
			}
			withheldCheckErr(t, "ReadParentCandidates' error", err)
		})
	}
	for _, name := range []string{"index_member_pair", "settings_key", "retired_generation"} {
		t.Run("read_repository_indexes/"+name, func(t *testing.T) {
			fixture := withheldReadyFixture(t, withheldFaultNamed(t, name))
			store, _ := gateTestClients(t, fixture, true, time.Now().Add(-2*time.Hour))
			indexes, err := store.ReadRepositoryIndexes(t.Context(), gateBuckets, gateRepo, gateRepositoryIDs[gateRepo], gateHash)
			if err != nil {
				t.Fatal(err)
			}
			read := indexes.Buckets[gateBuckets["central"]]
			if read.Err == nil {
				t.Fatalf("ReadRepositoryIndexes read central's malformed index with no error")
			}
			withheldCheckErr(t, "ReadRepositoryIndexes' bucket error", read.Err)
		})
	}
	t.Run("read_index/published_at", func(t *testing.T) {
		f := newPartialIndexPrepare(t, nil)
		f.fake.put(objectTestIndexName(), indexReadPrepareIndex(t, f, withheldIndexFault(withheldFaultNamed(t, "published_at"))))
		_, _, err := f.c.Objects.ReadIndex(t.Context(), objectTestBucket, objectTestRepo, objectTestRepositoryID, f.fixture.engine.Hash)
		if !errors.Is(err, ErrObjectIntegrity) {
			t.Errorf("ReadIndex = %v, want ErrObjectIntegrity", err)
		}
		withheldCheckErr(t, "ReadIndex's error", err)
	})
	t.Run("read_manifest/manifest_member_pair", func(t *testing.T) {
		f := newPartialIndexPrepare(t, nil)
		_, planted := withheldManifest(t, f)
		entry := f.fixture.entry
		entry.Generation, entry.Manifest = objectTestOtherGeneration, planted
		_, err := f.c.Objects.ReadManifest(t.Context(), objectTestBucket, objectTestRepo, objectTestRepositoryID, f.fixture.engine.Hash, entry)
		if !errors.Is(err, ErrObjectIntegrity) {
			t.Errorf("ReadManifest = %v, want ErrObjectIntegrity", err)
		}
		withheldCheckErr(t, "ReadManifest's error", err)
	})
	t.Run("check_entry/generation", func(t *testing.T) {
		_, store := newObjectTestStore(t)
		err := store.CheckEntry(t.Context(), objectTestBucket, objectTestRepo, objectTestRepositoryID, objectTestEngineHash, Entry{RepositoryID: objectTestRepositoryID, Generation: withheldPath})
		if !errors.Is(err, ErrObjectIntegrity) {
			t.Errorf("CheckEntry = %v, want ErrObjectIntegrity", err)
		}
		withheldCheckErr(t, "CheckEntry's error", err)
	})
}

// TestOutputWithholdingOneLine fails if a cause that holds a newline splits one record of
// ready's stderr, prepare's error or marks' log over two lines, or if a record prints the
// cause of a broken read twice. The newlines come from the store: a read that breaks off
// and whose resumed read fails joins the reader's close error, the same error, on a second
// line, and ready joins the reasons that no generation is usable.
func TestOutputWithholdingOneLine(t *testing.T) {
	t.Run("ready/cut_read", func(t *testing.T) {
		out, err := reviewFixesReadyServing(t, withheldCutServing)
		if err == nil {
			t.Errorf("Ready passed although the read of central's index broke off\n%s", strings.Join(out, "\n"))
		}
		withheldOneLine(t, "ready's stdout and error", gateWithdrawalAllLines(out, err), withheldCutCause)
	})
	t.Run("ready/no_usable_generation", func(t *testing.T) {
		fixture := gateWithdrawalFixture(t)
		fixture.index(t, gateBuckets["central"], gateRepo, gateWithdrawalIndex(t, fixture, gateBuckets["central"], nil, gateNewer))
		fixture.index(t, gateBuckets["west"], gateRepo, gateWithdrawalIndex(t, fixture, gateBuckets["west"], []string{gateNewer}, gateGeneration))
		out, err := gateWithdrawalReady(t, fixture, nil)
		if err == nil {
			t.Errorf("Ready passed although central lists only a withdrawn generation\n%s", strings.Join(out, "\n"))
		}
		withheldOneLine(t, "ready's stdout and error", gateWithdrawalAllLines(out, err), "generation "+gateNewer)
	})
	t.Run("prepare_failure/cut_read", func(t *testing.T) {
		var body []byte
		f := newPartialIndexPrepare(t, func(w http.ResponseWriter, r *http.Request) { withheldCut(w, r, body) })
		body = withheldEmptyIndex(t, f.fixture.engine)
		f.fake.put(objectTestIndexName(), body)
		result, err := f.prepare(t, objectTestBucket, partialIndexCentralBucket)
		if err == nil || result.Generation != "" {
			t.Fatalf("prepare = %+v, %v, want a failure", result, err)
		}
		withheldOneLine(t, "prepare's error", strings.Split(err.Error(), "\n"), withheldCutCause)
	})
	t.Run("marks/cut_read", func(t *testing.T) {
		log, err := withheldMarks(t, withheldCut, nil)
		lines := strings.Split(log, "\n")
		if err != nil {
			lines = append(lines, strings.Split(err.Error(), "\n")...)
		}
		withheldOneLine(t, "marks' log and error", lines, withheldCutCause)
	})
}

// TestOutputWithholdingCauseLine replaces the engine_hash_mismatch case of
// TestReviewFixesFailedPrepareKeepsCauseLine. It fails if the error of a prepare that fails
// after a partial read of central's index loses ErrIndexPartial or the cause's class, if no
// line apart from the typed reason names the index object, or if a line quotes the engine
// hash that the index lists in place of prepare's (ruling 145).
func TestOutputWithholdingCauseLine(t *testing.T) {
	t.Run("engine_hash_mismatch", func(t *testing.T) {
		object := "gs://" + partialIndexCentralBucket + "/" + objectTestIndexName()
		typed := partialIndexLine(partialIndexCentralBucket, objectTestIndexName())
		kind := partialIndexKindNamed(t, "engine_hash_mismatch", objectTestEngineHash, objectTestRepositoryID, objectTestOtherGeneration)
		f := newPartialIndexPrepare(t, func(w http.ResponseWriter, r *http.Request) { servePartialIndex(w, r, kind) })
		f.fake.putJSON(objectTestIndexName(), Index{Engine: f.fixture.engine})
		result, err := f.prepare(t, objectTestBucket, partialIndexCentralBucket)
		if result.Generation != "" || err == nil {
			t.Fatalf("prepare = %+v, %v, want a failure", result, err)
		}
		if !errors.Is(err, ErrIndexPartial) || !errors.Is(err, ErrObjectIntegrity) || errors.Is(err, ErrBaseMissing) {
			t.Errorf("failed prepare = %v, want ErrIndexPartial and ErrObjectIntegrity, not base-missing", err)
		}
		lines := strings.Split(err.Error(), "\n")
		if !slices.ContainsFunc(lines, func(line string) bool {
			return line != typed && !strings.Contains(line, "index-partial") && strings.Contains(line, object)
		}) {
			t.Errorf("no error line apart from the typed reason names %s:\n%s", object, err)
		}
		for _, text := range []string{err.Error(), f.log.String()} {
			if strings.Contains(text, partialIndexOtherEngine) {
				t.Errorf("prepare's output holds the planted text %q, the engine hash central's index lists:\n%s", partialIndexOtherEngine, text)
			}
		}
	})
}

// TestOutputWithholdingMisCasedWithdrawal replaces the "mis-cased withdrawal" case of
// TestReadyRejectsMalformedEntryBesideHealthyBase. It fails if a newer entry whose withdrawal
// member is spelled in another case is selected, if the reason does not name that generation
// and the index object, or if the reason quotes the member name read from the index.
func TestOutputWithholdingMisCasedWithdrawal(t *testing.T) {
	t.Run("mis_cased_withdrawal", func(t *testing.T) {
		gateTestRegistration(t)
		fixture := gateStorageFixture{objects: make(map[gateObjectKey][]byte)}
		for _, bucket := range gateBuckets {
			fixture.sources(t, bucket, 1, gateRepo)
			older := fixture.entry(t, bucket, gateRepo, gateGeneration, gateHead, 1)
			newer := fixture.entry(t, bucket, gateRepo, gateNewer, gateHead, 2)
			newer.Created = older.Created.Add(time.Second)
			newer.PublishedAt = older.PublishedAt.Add(time.Second)
			fixture.index(t, bucket, gateRepo, gateTestIndex(older, newer))
			key := gateObjectKey{bucket, gateIndexName(gateRepo), ""}
			member := []byte(`"withdrawn":false`)
			body := fixture.objects[key]
			if bytes.Count(body, member) != 2 {
				t.Fatalf("expected one canonical withdrawal field per entry: %s", body)
			}
			copy(body[bytes.LastIndex(body, member):], []byte(`"Withdrawn":false`))
		}
		store, lagClient := gateTestClients(t, fixture, true, time.Now().Add(-2*time.Hour))
		indexes, err := store.ReadRepositoryIndexes(t.Context(), gateBuckets, gateRepo, gateRepositoryIDs[gateRepo], gateHash)
		if err != nil {
			t.Fatal(err)
		}
		for _, bucket := range gateBuckets {
			object := "gs://" + bucket + "/" + gateIndexName(gateRepo)
			entry, err := store.NewestUsable(t.Context(), bucket, gateRepo, gateRepositoryIDs[gateRepo], indexes)
			if entry.Generation != "" || !errors.Is(err, ErrObjectIntegrity) || !strings.Contains(err.Error(), "generation "+gateNewer) || !strings.Contains(err.Error(), object) {
				t.Errorf("NewestUsable in %s = %q, %v, want no selection and an integrity reason naming generation %s and %s", bucket, entry.Generation, err, gateNewer, object)
			}
			if err != nil && strings.Contains(err.Error(), "Withdrawn") {
				t.Errorf("NewestUsable in %s holds the planted text %q, the member name read from the index: %v", bucket, "Withdrawn", err)
			}
		}
		image, err := ImageEngine(t.Context(), gateImage, gateImageEnv(t, gateDescriptor))
		if err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		err = Ready(t.Context(), store, gateBuckets, image, lagClient, &out)
		if err == nil {
			t.Fatalf("Ready passed with a mis-cased withdrawal member\n%s", &out)
		}
		lines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
		for _, bucket := range gateBuckets {
			checkGateLine(t, lines, "repo="+gateRepo+" bucket="+bucket+" status=not-ready", "generation "+gateNewer)
		}
		for _, text := range []string{out.String(), err.Error()} {
			if strings.Contains(text, "Withdrawn") {
				t.Errorf("Ready's output holds the planted text %q, the member name read from the index:\n%s", "Withdrawn", text)
			}
		}
	})
}

// TestOutputWithholdingFetchRecordFailure fails if Fetch, after a partial index read whose
// parsed withdrawal lists the named generation, stops on a failed tombstone write with an
// error that does not match ErrBaseMissing or does not say that the generation is withdrawn.
func TestOutputWithholdingFetchRecordFailure(t *testing.T) {
	t.Run("partial_read", func(t *testing.T) {
		f := newPartialIndexFetch(t)
		generation := f.fixture.entry.Generation
		kind := partialIndexKindNamed(t, "truncated_body", f.fixture.engine.Hash, objectTestRepositoryID, generation)
		path := "/storage/v1/b/" + objectTestBucket + "/o/" + objectTestIndexName()
		f.fake.handleRequest = func(w http.ResponseWriter, r *http.Request) bool {
			if r.Method != http.MethodGet || r.URL.Path != path || r.URL.Query().Get("alt") != "media" {
				return false
			}
			servePartialIndex(w, r, kind)
			return true
		}
		withheldDenyTombstones(t, f.repoDir)
		result, err := f.fetch(t)
		if result.Generation != "" {
			t.Errorf("Fetch installed %s after a parsed withdrawal", result.Generation)
		}
		withheldWithdrawnReason(t, "Fetch", err, generation)
	})
}

// TestOutputWithholdingPrepareRecordFailure fails if prepare, after it parses a withdrawal
// of a generation, stops on a failed tombstone write with an error that does not match
// ErrBaseMissing or does not say that the generation is withdrawn: in the download recheck,
// also beside a partial read of another bucket's index, and in the marks pass that reads
// the supplier of an installed base.
func TestOutputWithholdingPrepareRecordFailure(t *testing.T) {
	t.Run("download_recheck", func(t *testing.T) {
		f := newPartialIndexPrepare(t, nil)
		partialIndexSwapOnDownload(f.fake, f.fixture.entry, func() {
			f.fake.putJSON(objectTestIndexName(), withheldWithdrawnIndex(t, f.fixture.engine, objectTestGeneration))
		})
		withheldDenyTombstones(t, f.repoDir)
		result, err := f.prepare(t, objectTestBucket)
		if result.Generation != "" {
			t.Errorf("prepare installed %s after the recheck withdrew it", result.Generation)
		}
		withheldWithdrawnReason(t, "prepare", err, objectTestGeneration)
	})
	t.Run("download_recheck_beside_partial_read", func(t *testing.T) {
		f := newPartialIndexPrepare(t, nil)
		f.central.put(objectTestIndexName(), withheldFaultNamed(t, "index_member_pair").apply(t, withheldEmptyIndex(t, f.fixture.engine), ""))
		partialIndexSwapOnDownload(f.fake, f.fixture.entry, func() {
			f.fake.putJSON(objectTestIndexName(), withheldWithdrawnIndex(t, f.fixture.engine, objectTestGeneration))
		})
		withheldDenyTombstones(t, f.repoDir)
		result, err := f.prepare(t, objectTestBucket, partialIndexCentralBucket)
		if result.Generation != "" {
			t.Errorf("prepare installed %s after the recheck withdrew it", result.Generation)
		}
		withheldWithdrawnReason(t, "prepare", err, objectTestGeneration)
	})
	t.Run("installed_supplier", func(t *testing.T) {
		f := newPartialIndexPrepare(t, nil)
		if result, err := f.prepare(t, objectTestBucket); err != nil || result.Generation != objectTestGeneration {
			t.Fatalf("first prepare = %+v, %v, want %s installed", result, err, objectTestGeneration)
		}
		f.fake.putJSON(objectTestIndexName(), withheldWithdrawnIndex(t, f.fixture.engine, objectTestGeneration))
		withheldDenyTombstones(t, f.repoDir)
		result, err := f.prepare(t, objectTestBucket)
		if result.Generation != "" {
			t.Errorf("prepare selected %s after its supplier withdrew it", result.Generation)
		}
		withheldWithdrawnReason(t, "prepare", err, objectTestGeneration)
	})
}

// TestOutputWithholdingControls fails if withholding decoded text also drops what the
// outputs must keep: the typed index-partial line once for each partly read index, the
// error classes, the index object and entry position, and the storage service's text.
// It also fails if marks stops on a failed tombstone write with the base-missing or
// disk-low class, which main would report with an exit code other than 1.
func TestOutputWithholdingControls(t *testing.T) {
	typed := "index-partial: " + gateWithdrawalObject("central")
	for _, name := range []string{"entry_member_pair", "published_at", "index_member_pair", "engine_hash", "settings_key", "retired_generation"} {
		t.Run("ready_typed_line/"+name, func(t *testing.T) {
			out, err := gateWithdrawalReady(t, withheldReadyFixture(t, withheldFaultNamed(t, name)), nil)
			if err == nil {
				t.Errorf("Ready passed with a malformed index in central\n%s", strings.Join(out, "\n"))
			}
			indexReadOnce(t, gateWithdrawalAllLines(out, err), typed)
		})
	}
	for _, name := range []string{"index_member_pair", "engine_hash", "settings_key", "retired_generation"} {
		t.Run("index_classes/"+name, func(t *testing.T) {
			fixture := withheldReadyFixture(t, withheldFaultNamed(t, name))
			store, _ := gateTestClients(t, fixture, true, time.Now().Add(-2*time.Hour))
			indexes, err := store.ReadRepositoryIndexes(t.Context(), gateBuckets, gateRepo, gateRepositoryIDs[gateRepo], gateHash)
			if err != nil {
				t.Fatal(err)
			}
			read := indexes.Buckets[gateBuckets["central"]]
			if !errors.Is(read.Err, ErrIndexPartial) || !errors.Is(read.Err, ErrObjectIntegrity) || !strings.Contains(read.Err.Error(), gateWithdrawalObject("central")) {
				t.Errorf("central's read error = %v, want ErrIndexPartial and ErrObjectIntegrity naming %s", read.Err, gateWithdrawalObject("central"))
			}
		})
	}
	t.Run("entry_position/entry_member_pair", func(t *testing.T) {
		fixture := withheldReadyFixture(t, withheldFaultNamed(t, "entry_member_pair"))
		store, _ := gateTestClients(t, fixture, true, time.Now().Add(-2*time.Hour))
		indexes, err := store.ReadRepositoryIndexes(t.Context(), gateBuckets, gateRepo, gateRepositoryIDs[gateRepo], gateHash)
		if err != nil {
			t.Fatal(err)
		}
		_, err = store.NewestUsable(t.Context(), gateBuckets["central"], gateRepo, gateRepositoryIDs[gateRepo], indexes)
		if !errors.Is(err, ErrObjectIntegrity) || !strings.Contains(err.Error(), gateWithdrawalObject("central")) || !strings.Contains(err.Error(), "generation "+gateNewer) {
			t.Errorf("NewestUsable in central = %v, want ErrObjectIntegrity naming %s and generation %s", err, gateWithdrawalObject("central"), gateNewer)
		}
	})
	t.Run("prepare_failure_classes/index_member_pair", func(t *testing.T) {
		_, result, err := withheldPrepare(t, "index_member_pair", true)
		if result.Generation != "" || !errors.Is(err, ErrDiskLow) || !errors.Is(err, ErrIndexPartial) || !errors.Is(err, ErrObjectIntegrity) {
			t.Errorf("prepare = %+v, %v, want disk-low, ErrIndexPartial and ErrObjectIntegrity", result, err)
		}
		if err != nil {
			indexReadOnce(t, strings.Split(err.Error(), "\n"), partialIndexLine(partialIndexCentralBucket, objectTestIndexName()))
		}
	})
	t.Run("manifest_class/manifest_member_pair", func(t *testing.T) {
		f := newPartialIndexPrepare(t, nil)
		_, planted := withheldManifest(t, f)
		entry := f.fixture.entry
		entry.Generation, entry.Manifest = objectTestOtherGeneration, planted
		_, err := f.c.Objects.ReadManifest(t.Context(), objectTestBucket, objectTestRepo, objectTestRepositoryID, f.fixture.engine.Hash, entry)
		if !errors.Is(err, ErrObjectIntegrity) || !strings.Contains(err.Error(), "gs://"+objectTestBucket+"/"+planted.Object) {
			t.Errorf("ReadManifest = %v, want ErrObjectIntegrity naming gs://%s/%s", err, objectTestBucket, planted.Object)
		}
	})
	t.Run("storage_class/refused_read", func(t *testing.T) {
		f := newPartialIndexPrepare(t, withheldRefuse)
		f.fake.put(objectTestIndexName(), withheldEmptyIndex(t, f.fixture.engine))
		result, err := f.prepare(t, objectTestBucket, partialIndexCentralBucket)
		var api *googleapi.Error
		if result.Generation != "" || !errors.As(err, &api) || api.Code != http.StatusForbidden {
			t.Errorf("prepare = %+v, %v, want a failure that keeps the storage refusal as *googleapi.Error 403", result, err)
		}
	})
	t.Run("transport_text/refused_read", func(t *testing.T) {
		out, err := reviewFixesReadyServing(t, func([]byte) func(http.ResponseWriter, *http.Request) { return withheldRefuse })
		lines := gateWithdrawalAllLines(out, err)
		if !slices.ContainsFunc(lines, func(line string) bool {
			return strings.Contains(line, gateWithdrawalObject("central")) && strings.Contains(line, "storage refused the read")
		}) || !strings.Contains(strings.Join(lines, "\n"), withheldContinuation) {
			t.Errorf("ready's lines do not name %s with the storage service's whole message:\n%s", gateWithdrawalObject("central"), strings.Join(lines, "\n"))
		}
	})
	t.Run("marks_exit_class/tombstone_write", func(t *testing.T) {
		identity := prepareContractIdentity(1000)
		indexObject := "v1/" + lifecycleRepo + "/repositories/123456789/engines/" + identity.index.Hash + "/index.json"
		root := t.TempDir()
		marksInstalledBase(t, root, identity, lifecycleRepo, lifecycleGeneration, "fixture-west", objectTestRepositoryID)
		client := marksFixture(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/storage/v1/b/fixture-west/o/"+indexObject {
				t.Errorf("unexpected request %s", r.URL.Path)
				http.NotFound(w, r)
				return
			}
			writeMarksIndex(w, identity.index.Hash, lifecycleGeneration)
		})
		withheldDenyTombstones(t, filepath.Join(root, identity.index.Hash, lifecycleRepo))
		err := Consumer{Root: root, Objects: Store{Client: client}}.Marks(t.Context())
		if err == nil || errors.Is(err, ErrBaseMissing) || errors.Is(err, ErrDiskLow) {
			t.Errorf("Marks = %v, want a failure that main reports with exit code 1, not base-missing or disk-low", err)
		}
	})
}
