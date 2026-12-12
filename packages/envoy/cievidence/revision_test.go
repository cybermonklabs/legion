package cievidence_test

import (
	"bytes"
	"compress/flate"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"reflect"
	"runtime"
	"slices"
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

// unchecked is revision's text as EncodeRevision writes it, its JSON compressed, written with none
// of EncodeRevision's rules: the text a writer that bypasses EncodeRevision publishes.
func unchecked(t *testing.T, revision cievidence.Revision) []byte {
	t.Helper()
	plain, err := json.Marshal(struct {
		Kind string `json:"kind"`
		cievidence.Revision
	}{Kind: "ci-revision", Revision: revision})
	if err != nil {
		t.Fatal(err)
	}
	return deflate(t, plain)
}

// fullSuite is check suite id with every member: a workflow path, a workflow run and that run's
// attempts numbered 1 to attempts, each started an hour after the last.
func fullSuite(id int64, attempts int) cievidence.CheckSuite {
	suite := cievidence.CheckSuite{ID: id, WorkflowPath: ".github/workflows/ci.yaml", WorkflowRunID: 12000000000 + id}
	for number := 1; number <= attempts; number++ {
		suite.Attempts = append(suite.Attempts, cievidence.WorkflowAttempt{Number: number, StartedAt: observedAt.Add(time.Duration(number) * time.Hour)})
	}
	return suite
}

// workflowPath is a workflow path of size bytes, each an ASCII character.
func workflowPath(size int) string {
	const dir, ext = ".github/workflows/", ".yaml"
	return dir + strings.Repeat("a", size-len(dir)-len(ext)) + ext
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
					everyFieldStatus("ci/license", 7101, cievidence.StateError),
					everyFieldStatus("ci/preview", 7102, cievidence.StatePending),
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
	valid.Record.Statuses = []cievidence.Status{everyFieldStatus("ci/preview", 7201, cievidence.StateSuccess)}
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
			everyFieldStatus("ci/preview", 7201, cievidence.StateSuccess),
			everyFieldStatus("ci/license", 7202, cievidence.StateError),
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
// The test stays serial, so no other test allocates while it measures DecodeRevision.
func TestDecodeRevisionKeepsDiagnosticPathsInLinearMemory(t *testing.T) {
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

// TestARevisionWithCheckSuitesDecodes holds a revision to the check suites of the record it
// carries, whole, through its text on its head's subject: suites with every member, a workflow
// path, a workflow run id and attempts; suites known only by their ids, or by some of their
// members; and suites of a record with no check run and no status. Each suite's text names each
// member the suite holds and leaves out each it does not.
func TestARevisionWithCheckSuitesDecodes(t *testing.T) {
	withRuns := revisionOf(everyFieldRun(9701), everyFieldRun(9702))
	withRuns.Record.Statuses = []cievidence.Status{everyFieldStatus("ci/preview", 7401, cievidence.StateSuccess)}
	withRuns.Record.CheckSuites = []cievidence.CheckSuite{fullSuite(41200330001, 3), fullSuite(41200330002, 1)}
	idsOnly := revisionOf(everyFieldRun(9703))
	idsOnly.Record.CheckSuites = []cievidence.CheckSuite{{ID: 41200330003}, {ID: 41200330004}}
	someMembers := revisionOf(everyFieldRun(9704))
	someMembers.Record.CheckSuites = []cievidence.CheckSuite{
		{ID: 41200330005, WorkflowPath: "dynamic/github-code-scanning/codeql"},
		{ID: 41200330006, WorkflowRunID: 12041200330006},
		{ID: 41200330007, Attempts: fullSuite(41200330007, 2).Attempts},
	}
	noRuns := cievidence.Revision{
		Seq: 9, LowestSeq: 8, Complete: true,
		Record: cievidence.Record{Head: testHead, CheckSuites: []cievidence.CheckSuite{fullSuite(41200330008, 2), {ID: 41200330009}}},
	}
	for _, tc := range []struct {
		name     string
		revision cievidence.Revision
	}{
		{"a record of runs, statuses and suites with every member", withRuns},
		{"a record of suites known only by their ids", idsOnly},
		{"a record of suites known by some of their members", someMembers},
		{"a record of suites and no run and no status", noRuns},
	} {
		t.Run(tc.name, func(t *testing.T) {
			text, err := cievidence.EncodeRevision(tc.revision)
			if err != nil {
				t.Fatal(err)
			}
			if decoded := decode(t, tc.revision, text); !reflect.DeepEqual(decoded, tc.revision) {
				t.Fatalf("the revision read back is\n%+v\nwant\n%+v", decoded, tc.revision)
			}
			var members struct {
				Record struct {
					CheckSuites []map[string]json.RawMessage `json:"check_suites"`
				} `json:"record"`
			}
			plain := inflate(t, text)
			if err := json.Unmarshal(plain, &members); err != nil {
				t.Fatal(err)
			}
			if len(members.Record.CheckSuites) != len(tc.revision.Record.CheckSuites) {
				t.Fatalf("the revision's text holds %d check suites, want %d: %s", len(members.Record.CheckSuites), len(tc.revision.Record.CheckSuites), plain)
			}
			for i, suite := range tc.revision.Record.CheckSuites {
				want := []string{"id"}
				if suite.WorkflowPath != "" {
					want = append(want, "workflow_path")
				}
				if suite.WorkflowRunID != 0 {
					want = append(want, "workflow_run_id")
				}
				if len(suite.Attempts) > 0 {
					want = append(want, "attempts")
				}
				slices.Sort(want)
				if got := slices.Sorted(maps.Keys(members.Record.CheckSuites[i])); !slices.Equal(got, want) {
					t.Errorf("check suite %d's text names the members %q, want %q", suite.ID, got, want)
				}
				var attempts []map[string]json.RawMessage
				if raw, ok := members.Record.CheckSuites[i]["attempts"]; ok {
					if err := json.Unmarshal(raw, &attempts); err != nil {
						t.Fatal(err)
					}
				}
				for _, attempt := range attempts {
					if got := slices.Sorted(maps.Keys(attempt)); !slices.Equal(got, []string{"run_attempt", "run_started_at"}) {
						t.Errorf("an attempt of check suite %d's text names the members %q, want run_attempt and run_started_at", suite.ID, got)
					}
				}
			}
		})
	}
}

// TestACheckSuiteProblemRefusesEachBreach holds a revision's check suites to the contract's rules,
// each at its bound: EncodeRevision writes no revision that breaks one, and DecodeRevision refuses,
// with a *cievidence.NotARevisionError, the text of one that a writer bypassing EncodeRevision
// publishes. A suite's id is positive and its workflow run id not negative; its workflow path is
// UTF-8 with no U+0000, of at most 1,000 bytes; it holds at most 100 attempts, each numbered from
// 1 and with a start time; and attempt numbers and suite ids are each once and ascending. A
// workflow path that is no UTF-8 is held to EncodeRevision alone: no JSON text carries one, since
// JSON's decoder reads each byte of it that is no UTF-8 as U+FFFD.
func TestACheckSuiteProblemRefusesEachBreach(t *testing.T) {
	attempt := func(number int) cievidence.WorkflowAttempt {
		return cievidence.WorkflowAttempt{Number: number, StartedAt: observedAt.Add(time.Duration(number) * time.Hour)}
	}
	withSuites := func(suites ...cievidence.CheckSuite) cievidence.Revision {
		revision := revisionOf(everyFieldRun(9801))
		revision.Record.CheckSuites = suites
		return revision
	}
	// The text written without EncodeRevision's rules is EncodeRevision's own where the revision
	// keeps them, so DecodeRevision refuses each breach below for the breach alone.
	valid := withSuites(fullSuite(41200330001, 2), cievidence.CheckSuite{ID: 41200330002})
	text, err := cievidence.EncodeRevision(valid)
	if err != nil {
		t.Fatal(err)
	}
	if plain, own := inflate(t, unchecked(t, valid)), inflate(t, text); !bytes.Equal(plain, own) {
		t.Fatalf("the text written without EncodeRevision's rules is\n%s\nwant EncodeRevision's\n%s", plain, own)
	}
	if decoded := decode(t, valid, text); !reflect.DeepEqual(decoded, valid) {
		t.Fatalf("the revision read back is\n%+v\nwant\n%+v", decoded, valid)
	}
	for _, tc := range []struct {
		name  string
		suite cievidence.CheckSuite
	}{
		{"a suite of its id alone", cievidence.CheckSuite{ID: 1}},
		{"a workflow path of 1,000 bytes", cievidence.CheckSuite{ID: 1, WorkflowPath: workflowPath(1000)}},
		{"a workflow path of 500 two-byte characters, 1,000 bytes", cievidence.CheckSuite{ID: 1, WorkflowPath: strings.Repeat("é", 500)}},
		{"a workflow run id of 0", cievidence.CheckSuite{ID: 1, WorkflowPath: workflowPath(40), Attempts: []cievidence.WorkflowAttempt{attempt(1)}}},
		{"100 attempts", fullSuite(1, 100)},
		{"attempts numbered 1 and 3", cievidence.CheckSuite{ID: 1, Attempts: []cievidence.WorkflowAttempt{attempt(1), attempt(3)}}},
	} {
		t.Run("at the bound, "+tc.name, func(t *testing.T) {
			revision := withSuites(tc.suite)
			if decoded := roundTrip(t, revision); !reflect.DeepEqual(decoded, revision) {
				t.Fatalf("the revision read back is\n%+v\nwant\n%+v", decoded, revision)
			}
		})
	}
	for _, tc := range []struct {
		name   string
		suites []cievidence.CheckSuite
		why    string
		// encodeOnly says no JSON text carries the breach, so EncodeRevision alone is held to it.
		encodeOnly bool
	}{
		{name: "a suite id of 0", suites: []cievidence.CheckSuite{{ID: 0}}, why: "a check suite has the id 0"},
		{name: "a negative suite id", suites: []cievidence.CheckSuite{{ID: -1}}, why: "a check suite has the id -1"},
		{name: "a workflow path that is no UTF-8", suites: []cievidence.CheckSuite{{ID: 1, WorkflowPath: ".github/workflows/ci\xff.yaml"}},
			why: "check suite 1's workflow path is not UTF-8", encodeOnly: true},
		{name: "a workflow path holding U+0000", suites: []cievidence.CheckSuite{{ID: 1, WorkflowPath: ".github/workflows/ci\x00.yaml"}},
			why: "check suite 1's workflow path holds U+0000"},
		{name: "a workflow path of 1,001 bytes", suites: []cievidence.CheckSuite{{ID: 1, WorkflowPath: workflowPath(1001)}},
			why: "check suite 1's workflow path is 1001 bytes, above 1000"},
		{name: "a workflow path of 501 characters, 1,001 bytes", suites: []cievidence.CheckSuite{{ID: 1, WorkflowPath: "a" + strings.Repeat("é", 500)}},
			why: "check suite 1's workflow path is 1001 bytes, above 1000"},
		{name: "a negative workflow run id", suites: []cievidence.CheckSuite{{ID: 1, WorkflowRunID: -1}}, why: "check suite 1 has the workflow run id -1"},
		{name: "101 attempts", suites: []cievidence.CheckSuite{fullSuite(1, 101)}, why: "check suite 1 holds 101 attempts, above 100"},
		{name: "an attempt numbered 0", suites: []cievidence.CheckSuite{{ID: 1, Attempts: []cievidence.WorkflowAttempt{attempt(0)}}},
			why: "check suite 1 has an attempt numbered 0"},
		{name: "an attempt numbered -1", suites: []cievidence.CheckSuite{{ID: 1, Attempts: []cievidence.WorkflowAttempt{attempt(1), attempt(-1)}}},
			why: "check suite 1 has an attempt numbered -1"},
		{name: "an attempt number twice", suites: []cievidence.CheckSuite{{ID: 1, Attempts: []cievidence.WorkflowAttempt{attempt(1), attempt(1)}}},
			why: "attempt 1 of check suite 1 is in it twice"},
		{name: "attempt numbers out of order", suites: []cievidence.CheckSuite{{ID: 1, Attempts: []cievidence.WorkflowAttempt{attempt(2), attempt(1)}}},
			why: "attempt 1 of check suite 1 follows its attempt 2"},
		{name: "an attempt with no start time", suites: []cievidence.CheckSuite{{ID: 1, Attempts: []cievidence.WorkflowAttempt{{Number: 1}}}},
			why: "attempt 1 of check suite 1 has no start time"},
		{name: "a suite id twice", suites: []cievidence.CheckSuite{fullSuite(7, 1), {ID: 7}}, why: "check suite 7 is in the record twice"},
		{name: "suite ids out of order", suites: []cievidence.CheckSuite{{ID: 8}, {ID: 7}}, why: "check suite 7 follows check suite 8"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			revision := withSuites(tc.suites...)
			if _, err := cievidence.EncodeRevision(revision); err == nil || !strings.Contains(err.Error(), tc.why) {
				t.Errorf("EncodeRevision answers %v, want a refusal naming %q", err, tc.why)
			}
			if tc.encodeOnly {
				return
			}
			subject := cievidence.HeadSubject(revision.Head())
			decoded, err := cievidence.DecodeRevision(subject, unchecked(t, revision))
			var refusal *cievidence.NotARevisionError
			if !errors.As(err, &refusal) {
				t.Fatalf("DecodeRevision answers the revision %d of %s, %v; want a *NotARevisionError", decoded.Seq, decoded.Head(), err)
			}
			if refusal.Subject != subject || !strings.Contains(refusal.Reason, tc.why) {
				t.Fatalf("the refusal is %q on %q, want one naming %q on %q", refusal.Reason, refusal.Subject, tc.why, subject)
			}
			if !reflect.DeepEqual(decoded, cievidence.Revision{}) {
				t.Fatalf("a refused message decodes to the revision %d of %s, want nothing", decoded.Seq, decoded.Head())
			}
		})
	}
}
