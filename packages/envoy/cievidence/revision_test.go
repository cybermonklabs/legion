package cievidence_test

import (
	"bytes"
	"compress/flate"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cievidence"
)

// revisionOf is a revision of testHead's record holding runs, one change wide.
func revisionOf(runs ...cievidence.CheckRun) cievidence.Revision {
	return cievidence.Revision{
		Seq: 1765100000000100, LowestSeq: 1765100000000100, Settled: true, Complete: true,
		Record: cievidence.Record{Head: testHead, CheckRuns: runs},
	}
}

func everyFieldRevisionStatus(context string, id int64, state cievidence.StatusState) cievidence.Status {
	status := everyFieldStatus(context, id, state)
	status.CreatorLogin, status.CreatorID = "legion-tester[bot]", 271000
	return status
}

func TestOnlyLegacyRevisionStatusesCarryARequiredCreator(t *testing.T) {
	revision := revisionOf(everyFieldRun(9304))
	status := everyFieldStatus("ci/preview", 7103, cievidence.StatePending)
	revision.Record.Statuses = []cievidence.Status{status}
	if _, err := cievidence.EncodeRevision(revision); err == nil || !strings.Contains(err.Error(), "names no creator") {
		t.Fatalf("encode a legacy revision with an event-fed status: %v; want missing-creator refusal", err)
	}
	revision.Record.Statuses[0] = everyFieldRevisionStatus(status.Context, status.ID, status.State)
	text, err := cievidence.EncodeRevision(revision)
	if err != nil {
		t.Fatal(err)
	}
	plain := inflate(t, text)
	if !bytes.Contains(plain, []byte(`"creator_login":"legion-tester[bot]","creator_id":271000`)) {
		t.Fatalf("legacy revision lacks the released creator fields: %s", plain)
	}
}

// roundTrip is revision read back from its text on its head's subject.
func roundTrip(t *testing.T, revision cievidence.Revision) cievidence.Revision {
	t.Helper()
	text, err := cievidence.EncodeRevision(revision)
	if err != nil {
		t.Fatal(err)
	}
	return decode(t, revision, text)
}

// decode is text read as a revision on revision's head's subject.
func decode(t *testing.T, revision cievidence.Revision, text []byte) cievidence.Revision {
	t.Helper()
	decoded, err := cievidence.DecodeRevision(cievidence.HeadSubject(revision.Head()), text)
	if err != nil {
		t.Fatalf("decode the revision's own text (%d compressed bytes): %v", len(text), err)
	}
	return decoded
}

// deflate is plain compressed as EncodeRevision compresses a revision's JSON.
func deflate(t *testing.T, plain []byte) []byte {
	t.Helper()
	var compressed bytes.Buffer
	writer, err := flate.NewWriter(&compressed, 6)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Write(plain); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return compressed.Bytes()
}

// inflate is the JSON text, a revision's text, compresses.
func inflate(t *testing.T, text []byte) []byte {
	t.Helper()
	plain, err := io.ReadAll(flate.NewReader(bytes.NewReader(text)))
	if err != nil {
		t.Fatalf("decompress a revision's text: %v", err)
	}
	return plain
}

// TestARevisionDecodesToTheRecordItCarries holds a revision to the record it carries, whole,
// through its text on its head's subject: every check run, queued, in progress and completed,
// every status, its range, settled, complete and whether it answers a read.
func TestARevisionDecodesToTheRecordItCarries(t *testing.T) {
	queued := everyFieldRun(9301)
	queued.Status, queued.Conclusion, queued.CompletedAt, queued.Unresolved, queued.Read = cievidence.RunQueued, "", time.Time{}, false, nil
	running := everyFieldRun(9302)
	running.Status, running.Conclusion, running.CompletedAt, running.Unresolved, running.Read, running.WorkflowEvent = cievidence.RunInProgress, "", time.Time{}, false, nil, ""
	for _, tc := range []struct {
		name     string
		revision cievidence.Revision
	}{
		{"a record of every kind of run and status", cievidence.Revision{
			Seq: 1765100000000300, LowestSeq: 1765100000000100, Settled: false, Complete: true, AnswersRead: true,
			Record: cievidence.Record{
				Head:      testHead,
				CheckRuns: []cievidence.CheckRun{queued, running, everyFieldRun(9303)},
				Statuses: []cievidence.Status{
					everyFieldRevisionStatus("ci/license", 7101, cievidence.StateError),
					everyFieldRevisionStatus("ci/preview", 7102, cievidence.StatePending),
				},
			},
		}},
		{"a record with no run and no status, of a repository named with dots", cievidence.Revision{
			Seq: 7, LowestSeq: 7, Complete: true,
			Record: cievidence.Record{Head: cievidence.Head{Owner: "sjawhar", Repo: ".github..v2.", SHA: testHead.SHA}},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if decoded := roundTrip(t, tc.revision); !reflect.DeepEqual(decoded, tc.revision) {
				t.Fatalf("the revision read back is\n%+v\nwant\n%+v", decoded, tc.revision)
			}
		})
	}
}

// TestDecodeRevisionRefusesWhatIsNotARevisionOfItsSubject holds DecodeRevision to refusing, with a
// *cievidence.NotARevisionError, every message on a head's subject that is not a revision of that
// head as the contract writes it: a text that does not decompress, a JetStream API answer a caller
// had the server store there among them, one that decompresses to more than 16 MiB, one with a
// byte after the end of its compressed stream, a value of another kind, a revision of another
// head, a repeated decoded member name in any object at any depth, a member the contract does not
// know or one it lacks, and a revision that breaks a rule of the contract. A revision whose JSON
// is exactly 16 MiB, or valid JSON with reordered members, whitespace, and identical member names
// in separate objects, decodes.
func TestDecodeRevisionRefusesWhatIsNotARevisionOfItsSubject(t *testing.T) {
	valid := revisionOf(everyFieldRun(9401))
	valid.Record.Statuses = []cievidence.Status{everyFieldRevisionStatus("ci/preview", 7201, cievidence.StateSuccess)}
	subject := cievidence.HeadSubject(valid.Head())
	text, err := cievidence.EncodeRevision(valid)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cievidence.DecodeRevision(subject, text); err != nil {
		t.Fatalf("the revision's own text is refused: %v", err)
	}
	// changedOf is of, a revision's text, with change made to its members, compressed again.
	changedOf := func(of []byte, change func(members map[string]any)) []byte {
		var members map[string]any
		if err := json.Unmarshal(inflate(t, of), &members); err != nil {
			t.Fatal(err)
		}
		change(members)
		changedText, err := json.Marshal(members)
		if err != nil {
			t.Fatal(err)
		}
		return deflate(t, changedText)
	}
	// changed is the valid revision's text with change made to its members.
	changed := func(change func(members map[string]any)) []byte { return changedOf(text, change) }
	validPlain := string(inflate(t, text))
	// withInserted inserts inserted right after the first occurrence of after in validPlain.
	withInserted := func(after, inserted string) []byte {
		before, rest, found := strings.Cut(validPlain, after)
		if !found {
			t.Fatalf("the encoded revision's JSON does not hold %q", after)
		}
		return deflate(t, []byte(before+after+inserted+rest))
	}
	record := func(members map[string]any) map[string]any { return members["record"].(map[string]any) }
	run := func(members map[string]any) map[string]any {
		return record(members)["check_runs"].([]any)[0].(map[string]any)
	}
	// exact is the valid revision with its run's name grown until its JSON is 16 MiB, the most a
	// revision's text decompresses to, and beyond is the same text one byte longer.
	exact := valid
	exact.Record.CheckRuns = []cievidence.CheckRun{everyFieldRun(9401)}
	exact.Record.CheckRuns[0].Name += strings.Repeat("a", 16<<20-len(inflate(t, text)))
	exactText, err := cievidence.EncodeRevision(exact)
	if err != nil {
		t.Fatal(err)
	}
	if size := len(inflate(t, exactText)); size != 16<<20 {
		t.Fatalf("the revision of 16 MiB decompresses to %d bytes, want %d", size, 16<<20)
	}
	beyond := changedOf(exactText, func(m map[string]any) { run(m)["name"] = run(m)["name"].(string) + "a" })
	if size := len(inflate(t, beyond)); size != 16<<20+1 || len(beyond) > 1<<20 {
		t.Fatalf("the text beyond 16 MiB is %d bytes and decompresses to %d, want at most %d decompressing to %d", len(beyond), size, 1<<20, 16<<20+1)
	}
	otherRepo := valid
	otherRepo.Record.Head.Repo = "legion_v2"
	otherRepoText, _ := cievidence.EncodeRevision(otherRepo)
	otherSHA := valid
	otherSHA.Record.Head.SHA = strings.Repeat("0", 40)
	otherSHAText, _ := cievidence.EncodeRevision(otherSHA)
	for _, tc := range []struct {
		name    string
		subject string
		text    []byte
		why     string
	}{
		{"a stored JetStream publish answer", subject, []byte(`{"stream":"ENVOY_CI_REVISIONS","seq":7,"duplicate":false}`), "does not decompress"},
		{"a stored JetStream API error answer", subject,
			[]byte(`{"type":"io.nats.jetstream.api.v1.consumer_info_response","error":{"code":404,"err_code":10014,"description":"consumer not found"}}`), "does not decompress"},
		{"a revision's text cut short", subject, text[:len(text)/2], "does not decompress"},
		{"a text that decompresses to more than 16 MiB", subject, beyond, "more than 16777216 bytes"},
		{"a byte after the end of its compressed stream", subject, append(append([]byte{}, text...), 0), "after the end of its compressed stream"},
		{"a value of another kind", subject, changed(func(m map[string]any) { m["kind"] = "ci-head" }), "kind"},
		{"a revision with no kind", subject, changed(func(m map[string]any) { delete(m, "kind") }), "kind"},
		{"a revision of a repository whose name differs by a dot", cievidence.HeadSubject(cievidence.Head{Owner: "cybermonklabs", Repo: "legion.v2", SHA: testHead.SHA}), otherRepoText, "subject"},
		{"a revision of another head SHA", subject, otherSHAText, "subject"},
		{"a member the contract does not know", subject, changed(func(m map[string]any) { m["replayed"] = true }), "unknown field"},
		{"a member a run does not have", subject, changed(func(m map[string]any) { run(m)["retried"] = 2 }), "unknown field"},
		{"no complete", subject, changed(func(m map[string]any) { delete(m, "complete") }), ".complete"},
		{"no check runs", subject, changed(func(m map[string]any) { delete(record(m), "check_runs") }), ".record.check_runs"},
		{"a run with no output", subject, changed(func(m map[string]any) { delete(run(m), "output") }), ".record.check_runs[0].output"},
		{"a held run", subject, changed(func(m map[string]any) { run(m)["held"] = true }), "held"},
		{"a run of no App", subject, changed(func(m map[string]any) { run(m)["app_id"] = 0 }), "App id"},
		{"a run of a status GitHub does not give", subject, changed(func(m map[string]any) { run(m)["status"] = "done" }), "status"},
		{"a run twice", subject, changed(func(m map[string]any) {
			runs := record(m)["check_runs"].([]any)
			record(m)["check_runs"] = append(runs, runs[0])
		}), "twice"},
		{"an output above its bound", subject, changed(func(m map[string]any) {
			run(m)["output"] = map[string]any{"title": strings.Repeat("é", 1500), "summary": strings.Repeat("é", 501)}
		}), "above 2000"},
		{"a sequence of 0", subject, changed(func(m map[string]any) { m["seq"], m["lowest_seq"] = 0, 0 }), "sequence is 0"},
		{"a lowest sequence above the sequence", subject, changed(func(m map[string]any) { m["lowest_seq"] = m["seq"].(float64) + 1 }), "range"},
		{"a head GitHub cannot name", subject, changed(func(m map[string]any) { record(m)["head"].(map[string]any)["repo"] = "legion=v2" }), "no GitHub name"},
		{"a status with no creator", subject, changed(func(m map[string]any) {
			record(m)["statuses"].([]any)[0].(map[string]any)["creator_login"] = ""
		}), "creator"},
		{"no JSON", subject, deflate(t, []byte("ENVOY_CI_REVISIONS")), "not one JSON value"},
		{"two revisions in one message", subject, append(append([]byte{}, text...), text...), "after the end of its compressed stream"},
		{"a JSON array", subject, deflate(t, []byte("[1]")), "not a JSON object"},
		{"a repeated top-level kind with invalid before valid", subject, withInserted("{", `"kind":"not-a-revision",`), ".kind is repeated"},
		{"a repeated top-level kind with valid before invalid", subject, withInserted(`"kind":"ci-revision",`, `"kind":"not-a-revision",`), ".kind is repeated"},
		{"a repeated top-level kind with equal value", subject, withInserted("{", `"kind":"ci-revision",`), ".kind is repeated"},
		{"a repeated top-level kind spelled with an escape", subject, withInserted("{", `"\u006bind":"not-a-revision",`), ".kind is repeated"},
		{"a repeated top-level kind with an escaped equal-value second spelling", subject, withInserted(`"kind":"ci-revision",`, `"\u006bind":"ci-revision",`), ".kind is repeated"},
		{"a repeated member inside record", subject, withInserted(`"record":{`, `"head":{"owner":"other","repo":"other","sha":"0000000000000000000000000000000000000000"},`), ".record.head is repeated"},
		{"a repeated member inside record.head", subject, withInserted(`"head":{`, `"repo":"other",`), ".record.head.repo is repeated"},
		{"a repeated equal-value member inside a check run output", subject, withInserted(`"output":{`, `"title":"The legs passed",`), ".record.check_runs[0].output.title is repeated"},
		{"a repeated nested member spelled with an escape", subject, withInserted(`"head":{`, `"re\u0070o":"legion",`), ".record.head.repo is repeated"},
		{"a repeated member after a separate sibling object", subject, deflate(t, []byte(`{"earlier":{"value":0},"later":[{"value":0},{"value":0,"value":0}]}`)), ".later[1].value is repeated"},
		{"a repeated empty member inside nested arrays", subject, deflate(t, []byte(`{"items":[0,[{"":0,"":0}]]}`)), ".items[1][0]. is repeated"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			decoded, err := cievidence.DecodeRevision(tc.subject, tc.text)
			var refusal *cievidence.NotARevisionError
			if !errors.As(err, &refusal) {
				t.Fatalf("DecodeRevision answers the revision %d to %d of %s, %v; want a *NotARevisionError", decoded.LowestSeq, decoded.Seq, decoded.Head(), err)
			}
			if refusal.Subject != tc.subject || !strings.Contains(refusal.Reason, tc.why) {
				t.Fatalf("the refusal is %q on %q, want one naming %q on %q", refusal.Reason, refusal.Subject, tc.why, tc.subject)
			}
			if !reflect.DeepEqual(decoded, cievidence.Revision{}) {
				t.Fatalf("a refused message decodes to the revision %d to %d of %s, want nothing", decoded.LowestSeq, decoded.Seq, decoded.Head())
			}
		})
	}
	t.Run("a revision of exactly 16 MiB decompressed", func(t *testing.T) {
		decoded, err := cievidence.DecodeRevision(subject, exactText)
		if err != nil {
			t.Fatalf("the revision of 16 MiB is refused: %v", err)
		}
		if !reflect.DeepEqual(decoded, exact) {
			t.Fatal("the revision of 16 MiB reads back otherwise")
		}
	})
	t.Run("a valid revision with reordered members and whitespace", func(t *testing.T) {
		var members map[string]any
		if err := json.Unmarshal(inflate(t, text), &members); err != nil {
			t.Fatal(err)
		}
		formatted, err := json.MarshalIndent(members, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		decoded, err := cievidence.DecodeRevision(subject, deflate(t, formatted))
		if err != nil {
			t.Fatalf("a valid revision with reordered members and whitespace is refused: %v", err)
		}
		if !reflect.DeepEqual(decoded, valid) {
			t.Fatalf("the reordered revision read back is\n%+v\nwant\n%+v", decoded, valid)
		}
	})
	t.Run("a valid revision with identical member names in separate objects", func(t *testing.T) {
		multi := revisionOf(everyFieldRun(9401), everyFieldRun(9402))
		multi.Record.Statuses = []cievidence.Status{
			everyFieldRevisionStatus("ci/preview", 7201, cievidence.StateSuccess),
			everyFieldRevisionStatus("ci/license", 7202, cievidence.StateError),
		}
		multiText, err := cievidence.EncodeRevision(multi)
		if err != nil {
			t.Fatal(err)
		}
		var members map[string]any
		if err := json.Unmarshal(inflate(t, multiText), &members); err != nil {
			t.Fatal(err)
		}
		formatted, err := json.MarshalIndent(members, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		decoded, err := cievidence.DecodeRevision(subject, deflate(t, formatted))
		if err != nil {
			t.Fatalf("a valid revision with repeated member names across separate objects is refused: %v", err)
		}
		if !reflect.DeepEqual(decoded, multi) {
			t.Fatalf("the multi-object revision read back is\n%+v\nwant\n%+v", decoded, multi)
		}
	})
	held := valid
	held.Record.CheckRuns = []cievidence.CheckRun{everyFieldRun(9402)}
	held.Record.CheckRuns[0].Held = true
	if _, err := cievidence.EncodeRevision(held); err == nil {
		t.Error("EncodeRevision writes a revision that carries a held run")
	}
	above := exact
	above.Record.CheckRuns = []cievidence.CheckRun{exact.Record.CheckRuns[0]}
	above.Record.CheckRuns[0].Name += "a"
	if _, err := cievidence.EncodeRevision(above); err == nil {
		t.Error("EncodeRevision writes a revision whose JSON is above 16 MiB")
	}
}

// TestDecodeRevisionKeepsDiagnosticPathsInLinearMemory bounds allocated bytes, not allocation
// count: copying full path prefixes alone costs over 8 MiB for these objects and 6 MiB for these
// arrays. The fixtures hold less than 36 KiB and 18 KiB of JSON, respectively. The 4 MiB bound
// leaves room for decompression, JSON decoding and stack growth without permitting those copies.
// The test runs in its own process so unrelated goroutines do not contribute to TotalAlloc.
func TestDecodeRevisionKeepsDiagnosticPathsInLinearMemory(t *testing.T) {
	const child = "LEGION_CIEVIDENCE_ALLOC_CHILD"
	if os.Getenv(child) != "1" {
		binary, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.CommandContext(t.Context(), binary, "-test.run=^"+t.Name()+"$")
		cmd.Env = append(os.Environ(), child+"=1")
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("isolated allocation check: %v\n%s", err, output)
		}
		return
	}
	const (
		objectDepth  = 512
		arrayDepth   = 1024
		maxAllocated = 4 << 20
	)
	objectName := strings.Repeat("m", 63)
	subject := cievidence.HeadSubject(testHead)
	for _, tc := range []struct {
		name  string
		plain string
		why   string
	}{
		{"nested objects", strings.Repeat(`{"`+objectName+`":`, objectDepth) + "null" + strings.Repeat("}", objectDepth), "unknown field"},
		{"nested arrays", strings.Repeat("[null,null,null,", arrayDepth) + "null" + strings.Repeat("]", arrayDepth), "not a JSON object"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			compressed := deflate(t, []byte(tc.plain))
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			decoded, err := cievidence.DecodeRevision(subject, compressed)
			runtime.ReadMemStats(&after)
			if allocated := after.TotalAlloc - before.TotalAlloc; allocated > maxAllocated {
				t.Errorf("DecodeRevision allocated %d bytes for %d bytes of JSON, want at most %d", allocated, len(tc.plain), maxAllocated)
			}
			var refusal *cievidence.NotARevisionError
			if !errors.As(err, &refusal) {
				t.Fatalf("DecodeRevision answers %+v, %v; want a *NotARevisionError", decoded, err)
			}
			if refusal.Subject != subject || !strings.Contains(refusal.Reason, tc.why) {
				t.Errorf("the refusal is %q on %q, want one naming %q on %q", refusal.Reason, refusal.Subject, tc.why, subject)
			}
			if !reflect.DeepEqual(decoded, cievidence.Revision{}) {
				t.Errorf("a refused message decodes to %+v, want nothing", decoded)
			}
		})
	}
}

// TestARevisionKeepsItsInclusiveRecordSequenceRange holds a revision to the range of record
// changes it carries, from its first carried change to its last, both kept through its text, and
// to covering a change only of its own head, at either end of the range or inside it.
func TestARevisionKeepsItsInclusiveRecordSequenceRange(t *testing.T) {
	joined := revisionOf(everyFieldRun(9501))
	joined.LowestSeq, joined.Seq = 1765100000000100, 1765100000000300
	alone := revisionOf(everyFieldRun(9502))
	alone.LowestSeq, alone.Seq = 1765100000000500, 1765100000000500
	for _, revision := range []cievidence.Revision{joined, alone} {
		decoded := roundTrip(t, revision)
		if decoded.LowestSeq != revision.LowestSeq || decoded.Seq != revision.Seq {
			t.Errorf("the range read back is %d to %d, want %d to %d", decoded.LowestSeq, decoded.Seq, revision.LowestSeq, revision.Seq)
		}
	}
	otherOwner, otherRepo, otherSHA := testHead, testHead, testHead
	otherOwner.Owner, otherRepo.Repo, otherSHA.SHA = "sjawhar", "legion.v2", strings.Repeat("0", 40)
	for _, tc := range []struct {
		name     string
		revision cievidence.Revision
		head     cievidence.Head
		seq      uint64
		want     bool
	}{
		{"the first carried change", joined, testHead, 1765100000000100, true},
		{"a change joined between", joined, testHead, 1765100000000200, true},
		{"the last carried change", joined, testHead, 1765100000000300, true},
		{"a change before the first", joined, testHead, 1765100000000099, false},
		{"a change after the last", joined, testHead, 1765100000000301, false},
		{"a revision's one change", alone, testHead, 1765100000000500, true},
		{"a change of another owner's head", joined, otherOwner, 1765100000000200, false},
		{"a change of another repository's head", joined, otherRepo, 1765100000000200, false},
		{"a change of another head SHA", joined, otherSHA, 1765100000000200, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.revision.Covers(tc.head, tc.seq); got != tc.want {
				t.Fatalf("the revision %d to %d of %s covers %d of %s: %t, want %t",
					tc.revision.LowestSeq, tc.revision.Seq, tc.revision.Head(), tc.seq, tc.head, got, tc.want)
			}
		})
	}
}

// TestRevisionNewerOrdersBySequence holds RevisionNewer to the sequence of two revisions of one
// head, and to no order between two heads.
func TestRevisionNewerOrdersBySequence(t *testing.T) {
	held := revisionOf(everyFieldRun(9601))
	held.LowestSeq, held.Seq = 150, 200
	at := func(head cievidence.Head, seq uint64) cievidence.Revision {
		revision := held
		revision.Record.Head, revision.LowestSeq, revision.Seq = head, seq, seq
		return revision
	}
	otherRepo, otherSHA := testHead, testHead
	otherRepo.Repo, otherSHA.SHA = "legion_v2", strings.Repeat("0", 40)
	for _, tc := range []struct {
		name     string
		incoming cievidence.Revision
		want     bool
	}{
		{"a higher sequence", at(testHead, 201), true},
		{"the same sequence, sent again", at(testHead, 200), false},
		{"a lower sequence", at(testHead, 199), false},
		{"a higher sequence of another repository", at(otherRepo, 999), false},
		{"a higher sequence of another head SHA", at(otherSHA, 999), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := cievidence.RevisionNewer(held, tc.incoming); got != tc.want {
				t.Fatalf("RevisionNewer(%d of %s, %d of %s) = %t, want %t", held.Seq, held.Head(), tc.incoming.Seq, tc.incoming.Head(), got, tc.want)
			}
		})
	}
}
