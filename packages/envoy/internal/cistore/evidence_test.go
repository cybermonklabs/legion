package cistore

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// evidenceBucket creates the CI evidence bucket in conn's isolated testnats account, never a
// process-global bucket, and answers the account's JetStream, the bucket's jetstream handle and the
// bus handle a store and a writer are given (WithEvidenceBucket, WithWriterEvidenceBucket).
func evidenceBucket(t *testing.T, conn *nats.Conn) (jetstream.JetStream, jetstream.KeyValue, bus.KeyValue) {
	t.Helper()
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	kv, err := js.CreateKeyValue(t.Context(), jetstream.KeyValueConfig{Bucket: cievidence.EvidenceBucketName, Storage: jetstream.MemoryStorage})
	if err != nil {
		t.Fatal(err)
	}
	legacy, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	handle, err := bus.OpenKeyValue(t.Context(), conn, legacy, cievidence.EvidenceBucketName)
	if err != nil {
		t.Fatal(err)
	}
	return js, kv, handle
}

func evidenceRig(t *testing.T) (*Store, *Writer, jetstream.KeyValue) {
	t.Helper()
	conn, close := connectNATS(t)
	t.Cleanup(close)
	_, kv, handle := evidenceBucket(t, conn)
	s := openStore(t, conn, WithEvidenceBucket(handle))
	w := dispatchWriter(t, conn, WithWriterEvidenceBucket(handle))
	return s, w, kv
}

func capturedEvidenceRun(t *testing.T) contracts.CIObservation {
	t.Helper()
	// Start from contracts/testdata/ci/check_run-completed.json. AppSlug is supplied
	// because this captured webhook omits app.slug; every other field is captured.
	data, err := os.ReadFile("../contracts/testdata/ci/check_run-completed.json")
	if err != nil {
		t.Fatal(err)
	}
	var body map[string]any
	if err := json.Unmarshal(data, &body); err != nil {
		t.Fatal(err)
	}
	o, ok := contracts.GithubCIObservation("check_run", body["check_run"].(map[string]any), "Codertocat", "Hello-World", "2")
	if !ok {
		t.Fatal("captured run did not map")
	}
	o.AppSlug = "octocoders-linter"
	return o
}

func evidenceHead(o contracts.CIObservation) cievidence.Head {
	return cievidence.Head{Owner: o.Owner, Repo: o.Repo, SHA: o.SHA}
}

func evidenceOf(t *testing.T, s *Store, o contracts.CIObservation) evidenceValue {
	t.Helper()
	value, _, err := s.readEvidence(t.Context(), evidenceHead(o))
	if err != nil {
		t.Fatal(err)
	}
	if value.Seq == 0 {
		t.Fatal("head has no evidence")
	}
	return value
}

func observeEvidence(t *testing.T, s *Store, o contracts.CIObservation) {
	t.Helper()
	if err := s.Record(t.Context(), o); err != nil {
		t.Fatal(err)
	}
}

func answerEvidence(t *testing.T, w *Writer, o contracts.CIObservation, boundary uint64, at time.Time) {
	t.Helper()
	_, _, err := w.RecordAnswer(t.Context(), cievidence.ReadAnswer{Head: evidenceHead(o), Read: cievidence.ReadPoint{Boundary: boundary, ReadAt: at}, CheckRuns: []cievidence.CheckRun{evidenceRun(o)}})
	if err != nil {
		t.Fatal(err)
	}
}

func assertEvidenceAsk(t *testing.T, s *Store, o contracts.CIObservation, want bool) {
	t.Helper()
	_, err := s.kv().WatchHandle().Get(t.Context(), cievidence.AskKey(evidenceHead(o)))
	if (err == nil) != want {
		t.Fatalf("read request error = %v, want present %v", err, want)
	}
}

func TestTheCheckStateTable(t *testing.T) {
	for _, row := range []struct {
		name, first, next, conclusion string
		unresolved                    bool
	}{
		{"absent/queued", "", "queued", "", false},
		{"queued/in_progress", "queued", "in_progress", "", false},
		{"in_progress/completed", "in_progress", "completed", "success", false},
		{"completed/queued", "completed", "queued", "", false},
		{"completed/differing_completion", "completed", "completed", "failure", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			s, _, _ := evidenceRig(t)
			o := capturedEvidenceRun(t)
			if row.first != "" {
				o.Status = row.first
				observeEvidence(t, s, o)
			}
			o.Status, o.Conclusion = row.next, row.conclusion
			observeEvidence(t, s, o)
			run := evidenceOf(t, s, o).Record.CheckRuns[0]
			want := row.next
			if row.first == "completed" {
				want = "completed"
			}
			if string(run.Status) != want || run.Unresolved != row.unresolved {
				t.Fatalf("run = %+v", run)
			}
		})
	}
	t.Run("read_asked/late_old_observation", TestALateObservationOfAnUnknownHeadAsksARead)
	t.Run("read_answered/observation_after_boundary", TestAStaleObservationAfterAReadAnswerAsksAnotherRead)
	t.Run("read_answer_before_observation", TestAReadAnswerOfAQueuedRunIsMovedOnByItsProgress)
	t.Run("read_answer_after_observation", TestAReadAnswerSettlesWhatTheRecordHeldAtItsBoundary)
	t.Run("older_read_answer_arriving_last", TestAnOlderReadAnswerArrivingLastChangesNothing)
	t.Run("held/a_run_the_build_before_wrote", TestARunTheBuildBeforeWroteIsFoldedIntoTheHeadRecord)
	t.Run("expired/late_old_observation", TestAnExpiredRecordTakesNoLateOldPass)
}

func TestTwoAppsChecksOfOneNameAreTwoChecks(t *testing.T) {
	s, _, _ := evidenceRig(t)
	// Derived from contracts/testdata/ci/check_run-completed.json: change only
	// app.id, app.slug and check_run.id for the second App's check of this name.
	a := capturedEvidenceRun(t)
	b := a
	b.AppID, b.AppSlug, b.CheckRunID = "90002", "second-app", a.CheckRunID+1
	observeEvidence(t, s, a)
	observeEvidence(t, s, b)
	runs := evidenceOf(t, s, a).Record.CheckRuns
	if len(runs) != 2 || runs[0].AppID == runs[1].AppID {
		t.Fatalf("runs = %+v", runs)
	}
	if run, ok := cievidence.NewestRunOfName(runs, a.CheckName); !ok || run.ID != int64(b.CheckRunID) {
		t.Fatalf("newest = %+v, %v", run, ok)
	}
}

func TestOneSHAOnTwoPullRequestsIsOneRecord(t *testing.T) {
	s, _, kv := evidenceRig(t)
	o := capturedEvidenceRun(t)
	observeEvidence(t, s, o)
	before := evidenceOf(t, s, o)
	o.Number = "3"
	observeEvidence(t, s, o)
	after := evidenceOf(t, s, o)
	keys, err := kv.Keys(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	sources := slices.DeleteFunc(slices.Clone(keys), func(key string) bool { return !strings.Contains(key, "."+sourceKeyPrefix) })
	if len(sources) != 1 || before.Seq != after.Seq {
		t.Fatalf("keys=%v sequences=%d,%d", keys, before.Seq, after.Seq)
	}
	// Pull request 3's record was written after a change that committed nothing, so only pull
	// request 2's, written after the change that made the series, joins the series' written key.
	if written := writtenKeyOf(t, s, evidenceHeadOf(o), after.Series); !slices.Equal(written, []string{"2"}) {
		t.Fatalf("the series' written key holds %v, want pull request 2 alone", written)
	}
	for _, n := range []string{"2", "3"} {
		if getState(t, s, o.Owner, o.Repo, n, o.SHA).Checks[o.CheckName].CheckRunID != checkRunID(o.CheckRunID) {
			t.Fatal("missing per-PR record")
		}
	}
}

func TestACompletionBeforeItsQueuedObservationStaysCompleted(t *testing.T) {
	s, _, _ := evidenceRig(t)
	o := capturedEvidenceRun(t)
	observeEvidence(t, s, o)
	before := evidenceOf(t, s, o)
	o.Status, o.Conclusion = "queued", ""
	observeEvidence(t, s, o)
	after := evidenceOf(t, s, o)
	if after.Seq != before.Seq || after.Record.CheckRuns[0].Status != cievidence.RunCompleted {
		t.Fatalf("before=%+v after=%+v", before, after)
	}
}

func TestANewerPendingStatusReplacesAnOlderSuccess(t *testing.T) {
	s, w, _ := evidenceRig(t)
	o := capturedEvidenceRun(t)
	// Start from the success in contracts/testdata/github/175d7a859059de58dca3d18822fd5e9d42adcdbf/statuses.json.
	// The second row changes only id, state and created_at; context and creator stay captured.
	data, err := os.ReadFile("../contracts/testdata/github/175d7a859059de58dca3d18822fd5e9d42adcdbf/statuses.json")
	if err != nil {
		t.Fatal(err)
	}
	var pages [][]map[string]any
	if err := json.Unmarshal(data, &pages); err != nil {
		t.Fatal(err)
	}
	st, ok := contracts.GithubStatusObservation(pages[0][0], o.Owner, o.Repo, o.Number, o.SHA)
	if !ok {
		t.Fatal("captured status did not map")
	}
	st.State, st.CreatedAt = "success", "2026-12-01T00:00:00Z"
	if _, err := w.RecordStatus(t.Context(), st); err != nil {
		t.Fatal(err)
	}
	older := st
	st.ID, st.State, st.CreatedAt = st.ID+"0", "pending", "2026-12-01T00:01:00Z"
	if _, err := w.RecordStatus(t.Context(), st); err != nil {
		t.Fatal(err)
	}
	// Deliver the older success last too: arrival order must not select it.
	before := evidenceOf(t, s, o).Seq
	if _, err := w.RecordStatus(t.Context(), older); err != nil {
		t.Fatal(err)
	}
	if evidenceOf(t, s, o).Seq != before {
		t.Fatal("older status committed")
	}
	// Metadata-only repeats of the newest status are equal too.
	st.Description = "a repeated read with different text"
	if _, err := w.RecordStatus(t.Context(), st); err != nil {
		t.Fatal(err)
	}
	if evidenceOf(t, s, o).Seq != before {
		t.Fatal("equal status committed")
	}
	v := evidenceOf(t, s, o)
	if len(v.Record.Statuses) != 1 || v.Record.Statuses[0].State != cievidence.StatePending {
		t.Fatalf("statuses=%+v", v.Record.Statuses)
	}
	if getState(t, s, o.Owner, o.Repo, o.Number, o.SHA).Statuses[st.Context].State != "success" {
		t.Fatal("legacy record lost terminal status")
	}
}

// Two builds of the re-keyed fold give the same record, and the same revision, for the same writes
// in either order (R6). Each case's writes run in both orders, each order in a subtest of its own,
// so on a store of its own NATS account (testnats keys the account by the test's name), and each
// asserts its store holds no evidence of the head before its first write. The two evidence records,
// and the revisions each one encodes, must match apart from the stores' own sequences. A run two
// completions leave unresolved is stored in a form of the observations alone (unresolve): two
// differing webhook completions, and a sparse completion bridged from the build before's record
// against a webhook completion, whichever arrives first.
func TestTwoWritesOfOneHeadGiveOneRecordInEitherOrder(t *testing.T) {
	completed := capturedEvidenceRun(t)
	queued := completed
	queued.Status, queued.Conclusion = "queued", ""
	failed := completed
	failed.Conclusion = "failure"
	type step func(t *testing.T, g *guardRig)
	written := func(o contracts.CIObservation) step {
		return func(t *testing.T, g *guardRig) {
			t.Helper()
			if _, err := g.writer.RecordRuns(t.Context(), []contracts.CIObservation{o}); err != nil {
				t.Fatal(err)
			}
		}
	}
	observed := func(o contracts.CIObservation) step {
		return func(t *testing.T, g *guardRig) { t.Helper(); observeEvidence(t, g.store, o) }
	}
	legacy := func(o contracts.CIObservation) step {
		return func(t *testing.T, g *guardRig) { t.Helper(); g.legacyWrite(t, o) }
	}
	for _, tc := range []struct {
		name       string
		first      []step
		second     []step
		then       []step
		unresolved bool
	}{
		{name: "a queued state and a completion", first: []step{written(queued)}, second: []step{observed(completed)}},
		{name: "two differing completions", first: []step{observed(completed)}, second: []step{observed(failed)}, unresolved: true},
		// The last write of the webhook completion bridges the build before's record where it came
		// second, so both orders hold the same writes.
		{name: "a sparse bridged completion and a webhook completion", first: []step{legacy(completed)}, second: []step{observed(failed)},
			then: []step{observed(failed)}, unresolved: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var records []cievidence.Record
			var revisions [][]byte
			for _, reversed := range []bool{false, true} {
				t.Run(fmt.Sprintf("reversed %t", reversed), func(t *testing.T) {
					g := newGuardRig(t)
					if !g.store.evidence.Opened() {
						t.Fatal("the rig's store opened no evidence bucket, so its freshness cannot be read")
					}
					if stale, seq, err := g.store.readEvidence(t.Context(), evidenceHeadOf(completed)); err != nil || seq != 0 || stale.Series != "" {
						t.Fatalf("the store holds evidence of the head at %d (series %q, %v) before its first write: not a fresh store", seq, stale.Series, err)
					}
					steps := slices.Concat(tc.first, tc.second, tc.then)
					if reversed {
						steps = slices.Concat(tc.second, tc.first, tc.then)
					}
					for _, s := range steps {
						s(t, g)
					}
					value := evidenceOf(t, g.store, completed)
					for i := range value.Record.CheckRuns {
						value.Record.CheckRuns[i].Seq = 0
					}
					if run := value.Record.CheckRuns[0]; tc.unresolved && (!run.Unresolved || run.Conclusion != "" || !run.StartedAt.IsZero() ||
						!run.CompletedAt.IsZero() || run.Output != (cievidence.Output{}) || run.Held) {
						t.Fatalf("the unresolved run is stored as %+v, want it unresolved with no conclusion, times or output", run)
					}
					revision := value.revision()
					revision.Seq, revision.LowestSeq = 1, 1
					data, err := cievidence.EncodeRevision(revision)
					if err != nil {
						t.Fatal(err)
					}
					records, revisions = append(records, value.Record), append(revisions, data)
				})
			}
			if len(records) != 2 {
				t.Fatalf("%d orders ran to the end, want both", len(records))
			}
			if !reflect.DeepEqual(records[0], records[1]) {
				t.Fatalf("the evidence records differ by arrival order:\n%+v\n%+v", records[0], records[1])
			}
			if !bytes.Equal(revisions[0], revisions[1]) {
				t.Fatalf("the revisions differ by arrival order:\n%s\n%s", revisions[0], revisions[1])
			}
		})
	}
}

func unresolvedEvidence(t *testing.T) (*Store, *Writer, contracts.CIObservation) {
	t.Helper()
	s, w, _ := evidenceRig(t)
	o := capturedEvidenceRun(t)
	observeEvidence(t, s, o)
	o.Conclusion = "failure"
	observeEvidence(t, s, o)
	return s, w, o
}

// Two different completions of one id leave it unresolved, keeping neither completion's conclusion,
// times or output: the stored run depends on the two observations, not on which came first
// (TestTwoWritesOfOneHeadGiveOneRecordInEitherOrder), and it asks for a read.
func TestTwoDifferentCompletionsOfOneIDAreUnresolved(t *testing.T) {
	s, _, o := unresolvedEvidence(t)
	run := evidenceOf(t, s, o).Record.CheckRuns[0]
	if !run.Unresolved || run.Conclusion != "" || !run.StartedAt.IsZero() || !run.CompletedAt.IsZero() || run.Output != (cievidence.Output{}) ||
		run.AppSlug == "" || run.URL == "" || run.CheckSuiteID <= 0 || run.Held {
		t.Fatalf("run=%+v, want it unresolved with its identity and no conclusion, times or output", run)
	}
	assertEvidenceAsk(t, s, o, true)
}

// A run a revision carried stays in the revisions when two sparse completions from the build
// before's records leave it unresolved: still held, it keeps its last full row, the whole state
// from before them, and the revision carries that row, never nothing.
func TestAHeldUnresolvedRunKeepsTheRowARevisionCarried(t *testing.T) {
	g := newGuardRig(t)
	running := capturedEvidenceRun(t)
	running.Status, running.Conclusion, running.CompletedAt = "in_progress", "", ""
	observeEvidence(t, g.store, running)
	passed := capturedEvidenceRun(t)
	g.legacyWrite(t, passed)
	observeEvidence(t, g.store, running)
	failed := passed
	failed.Conclusion, failed.Number = "failure", "8"
	g.legacyWrite(t, failed)
	other := running
	other.Number = "8"
	observeEvidence(t, g.store, other)
	value := evidenceOf(t, g.store, running)
	if run := runIn(t, value, running); !run.Unresolved || !run.Held {
		t.Fatalf("the two sparse completions left the run %+v, want it unresolved and held", run)
	}
	if rows := value.revisionRecord().CheckRuns; len(rows) != 1 || rows[0].Status != cievidence.RunInProgress || rows[0].Unresolved {
		t.Fatalf("the revision carries %+v, want the in-progress row from before the sparse completions", rows)
	}
}
func TestAnUnresolvedCheckNeverPasses(t *testing.T) {
	s, _, o := unresolvedEvidence(t)
	v := evidenceOf(t, s, o)
	if classify(evidenceCheck(v.Record.CheckRuns[0])) == catPassed || v.settled() {
		t.Fatal("unresolved run passed")
	}
}

// An unresolved check is projected running, with no conclusion and no observed time: no completion
// of it stands, so none dates it.
func TestAnUnresolvedCheckIsProjectedRunning(t *testing.T) {
	s, _, o := unresolvedEvidence(t)
	run := evidenceOf(t, s, o).Record.CheckRuns[0]
	check := evidenceCheck(run)
	if check.Status != "in_progress" || check.Conclusion != "" || check.ObservedAt != "" || check.URL == "" {
		t.Fatalf("projection=%+v", check)
	}
}
func TestAReadAnswerOfAQueuedRunIsMovedOnByItsProgress(t *testing.T) {
	for _, initial := range []string{"queued", "in_progress"} {
		t.Run(initial, func(t *testing.T) {
			s, w, _ := evidenceRig(t)
			o := capturedEvidenceRun(t)
			o.Status, o.Conclusion = initial, ""
			answerEvidence(t, w, o, 0, evidenceReadTime())
			if initial == "queued" {
				o.Status = "in_progress"
				observeEvidence(t, s, o)
				if evidenceOf(t, s, o).Record.CheckRuns[0].Status != cievidence.RunInProgress {
					t.Fatal("progress lost")
				}
			}
			o.Status, o.Conclusion = "completed", "success"
			observeEvidence(t, s, o)
			if evidenceOf(t, s, o).Record.CheckRuns[0].Status != cievidence.RunCompleted {
				t.Fatal("completion lost")
			}
		})
	}
}
func TestADelayedReadOfAQueuedRunMovesNoCompletedCheckBack(t *testing.T) {
	s, w, _ := evidenceRig(t)
	o := capturedEvidenceRun(t)
	observeEvidence(t, s, o)
	o.Status, o.Conclusion = "queued", ""
	answerEvidence(t, w, o, 0, evidenceReadTime())
	if evidenceOf(t, s, o).Record.CheckRuns[0].Status != cievidence.RunCompleted {
		t.Fatal("delayed read regressed completion")
	}
}
func TestAReadAnswerSettlesWhatTheRecordHeldAtItsBoundary(t *testing.T) {
	s, w, o := unresolvedEvidence(t)
	v := evidenceOf(t, s, o)
	answerEvidence(t, w, o, v.Seq, evidenceReadTime())
	v = evidenceOf(t, s, o)
	if v.Record.CheckRuns[0].Unresolved || v.Record.CheckRuns[0].Conclusion != cievidence.ConclusionFailure || !v.Complete {
		t.Fatalf("value=%+v", v)
	}
}
func TestAStaleObservationAfterAReadAnswerAsksAnotherRead(t *testing.T) {
	s, w, _ := evidenceRig(t)
	o := capturedEvidenceRun(t)
	answerEvidence(t, w, o, 0, evidenceReadTime())
	o.Conclusion = "failure"
	observeEvidence(t, s, o)
	v := evidenceOf(t, s, o)
	if !v.Record.CheckRuns[0].Unresolved {
		t.Fatal("post-boundary completion was settled")
	}
	assertEvidenceAsk(t, s, o, true)
	// A read begun before this completion cannot settle it either.
	answerEvidence(t, w, o, 0, evidenceReadTime().Add(time.Second))
	if !evidenceOf(t, s, o).Record.CheckRuns[0].Unresolved {
		t.Fatal("old boundary settled a later completion")
	}
}
func TestAnOlderReadAnswerArrivingLastChangesNothing(t *testing.T) {
	s, w, _ := evidenceRig(t)
	o := capturedEvidenceRun(t)
	at := evidenceReadTime()
	answerEvidence(t, w, o, 0, at)
	v := evidenceOf(t, s, o)
	o.Conclusion = "failure"
	answerEvidence(t, w, o, v.Seq, at.Add(time.Second))
	before := evidenceOf(t, s, o)
	o.Conclusion = "success"
	answerEvidence(t, w, o, 0, at)
	after := evidenceOf(t, s, o)
	if !reflect.DeepEqual(before.Record, after.Record) || after.Seq <= before.Seq {
		t.Fatalf("old answer moved state or took no sequence: %+v %+v", before, after)
	}
}
func TestALateObservationOfAnUnknownHeadAsksARead(t *testing.T) {
	t.Run("completed run", func(t *testing.T) {
		s, _, _ := evidenceRig(t)
		o := capturedEvidenceRun(t)
		observeEvidence(t, s, o)
		if evidenceOf(t, s, o).Complete {
			t.Fatal("observation made complete record")
		}
		assertEvidenceAsk(t, s, o, true)
	})
	t.Run("completed suite", func(t *testing.T) {
		s, _, _ := evidenceRig(t)
		o := capturedEvidenceRun(t)
		// The captured run's own suite (check_run.check_suite in
		// contracts/testdata/ci/check_run-completed.json), observed completed first.
		suite := contracts.CIObservation{Owner: o.Owner, Repo: o.Repo, Number: o.Number, SHA: o.SHA, SuiteID: o.CheckSuiteID, AppID: o.AppID,
			Status: "completed", Conclusion: "success", ObservedAt: o.CompletedAt}
		if err := s.RecordSuite(t.Context(), suite); err != nil {
			t.Fatal(err)
		}
		if evidenceOf(t, s, o).Complete {
			t.Fatal("suite observation made complete record")
		}
		assertEvidenceAsk(t, s, o, true)
	})
}
func TestARecordNotCompleteStillSettles(t *testing.T) {
	s, _, _ := evidenceRig(t)
	o := capturedEvidenceRun(t)
	observeEvidence(t, s, o)
	v := evidenceOf(t, s, o)
	if v.Complete || !v.settled() {
		t.Fatalf("complete=%v settled=%v", v.Complete, v.settled())
	}
	st := getState(t, s, o.Owner, o.Repo, o.Number, o.SHA)
	if !settlementReady(st) {
		t.Fatal("incomplete evidence blocked legacy settlement")
	}
}
func TestACompletedRunWithNoClassIsHeldAndAsksARead(t *testing.T) {
	for _, conclusion := range []string{"", "pending", "waiting"} {
		t.Run(conclusion, func(t *testing.T) {
			s, _, _ := evidenceRig(t)
			o := capturedEvidenceRun(t)
			o.Conclusion = conclusion
			observeEvidence(t, s, o)
			v := evidenceOf(t, s, o)
			if !v.Record.CheckRuns[0].Held || v.settled() || v.Complete {
				t.Fatalf("value=%+v", v)
			}
			assertEvidenceAsk(t, s, o, true)
		})
	}
}

// A record whose compressed bytes would pass the record bound gives way its runs' output before it
// gives a run, and logs it: runs whose output is at its bound and random, which deflate shrinks to no
// less than about three quarters, pass 384 KiB compressed with their output and fit without it.
func TestAHeadRecordAtItsBoundDropsOutputBeforeARun(t *testing.T) {
	s, w, kv := evidenceRig(t)
	var logs bytes.Buffer
	w.store.logger = logging.NewWithWriter("test", &logs)
	o := capturedEvidenceRun(t)
	random := rand.New(rand.NewPCG(8376, 3))
	runs := make([]contracts.CIObservation, 300)
	for i := range runs {
		runs[i] = o
		runs[i].CheckRunID += uint64(i)
		runs[i].OutputSummary = randomText(random, cievidence.OutputRunes)
	}
	// The legacy projection has one name and stays below its independent bound.
	if _, err := w.RecordRuns(t.Context(), runs); err != nil {
		t.Fatal(err)
	}
	v := evidenceOf(t, s, o)
	entry, err := kv.Get(t.Context(), evidencePrefix(evidenceHead(o))+sourceKeyPrefix+v.Series)
	if err != nil {
		t.Fatal(err)
	}
	frame, err := sourceParts(entry.Value())
	if err != nil {
		t.Fatal(err)
	}
	if len(frame.record) > maxRecordBytes || len(v.Record.CheckRuns) != len(runs) {
		t.Fatalf("compressed bytes=%d runs=%d", len(frame.record), len(v.Record.CheckRuns))
	}
	for _, run := range v.Record.CheckRuns {
		if run.Output.Title != "" || run.Output.Summary != "" {
			t.Fatal("output not removed before identity")
		}
	}
	if !strings.Contains(logs.String(), "ci evidence output dropped at record bound") {
		t.Fatalf("no bound line: %s", logs.String())
	}
}
func TestAnEqualObservationIsNoChange(t *testing.T) {
	s, _, _ := evidenceRig(t)
	o := capturedEvidenceRun(t)
	observeEvidence(t, s, o)
	before := evidenceOf(t, s, o)
	o.AppID, o.AppSlug, o.OutputTitle, o.CheckSuiteID = "999", "other", "new output", "999"
	observeEvidence(t, s, o)
	after := evidenceOf(t, s, o)
	if !reflect.DeepEqual(before, after) {
		t.Fatal("metadata-only observation committed")
	}
	other := o
	other.CheckRunID++
	observeEvidence(t, s, other)
	before = evidenceOf(t, s, o)
	observeEvidence(t, s, o)
	after = evidenceOf(t, s, o)
	if !reflect.DeepEqual(before, after) {
		t.Fatal("equal observation after another run committed")
	}

	t.Run("a source-established sparse queued run without a prior full row", func(t *testing.T) {
		c := newCarriedRig(t)
		queued := capturedRunAt(t, "queued")
		queued.ObservedAt = queued.StartedAt
		if err := c.main.Record(t.Context(), queued); err != nil {
			t.Fatal(err)
		}
		legacy := c.record(t)
		if check := legacy.Checks[queued.CheckName]; legacy.Ext != nil || check.Status != "queued" || check.ObservedAt != queued.ObservedAt {
			t.Fatalf("the old writer did not leave genuine queued source with its observed time: %+v", legacy)
		}
		before := c.r.snapshot(t, c.head)
		publishedBefore := c.r.streamLastSeq(t)
		if before.source.Seq != 0 {
			t.Fatal("the isolated fixture already has a source series")
		}
		if rewritten, err := c.r.store.bridgeBeforeClaim(c.key); err != nil || !rewritten {
			t.Fatalf("the bridge of the genuine queued source answered %t, %v", rewritten, err)
		}
		created := c.value(t)
		held := runIn(t, created, queued)
		if created.Seq == 0 || created.Ledger.Changes != before.source.Ledger.Changes+1 ||
			!held.Held || held.Status != cievidence.RunQueued || held.Seq != 0 || held.Unresolved ||
			len(created.LowerBounds) != 0 || len(created.LastFull) != 0 {
			t.Fatalf("initial series creation did not take genuine sparse queued source at one version, without a prior full row or display provenance: %+v", created)
		}
		if !held.StartedAt.Equal(parseEvidenceTime(queued.ObservedAt)) || !held.CompletedAt.IsZero() {
			t.Fatalf("the sparse source lost the legacy ObservedAt-to-StartedAt mapping: %+v", held)
		}
		guard := liveGuard(t, created, queued)
		if guard.Seq != created.Seq || created.LegacyGuardAt == 0 {
			t.Fatalf("initial creation did not seed its live Option X guard: %+v", created.Guards)
		}
		revision := c.next(t, "the revision of the initial sparse queued series")
		if revision.Complete || len(revision.Record.CheckRuns) != 0 || c.r.streamLastSeq(t) != publishedBefore+1 {
			t.Fatalf("initial creation must publish exactly one incomplete revision with the held run omitted: %+v", revision)
		}
		assertEvidenceAsk(t, c.r.store, queued, true)

		snapshot := c.r.snapshot(t, c.head)
		if !snapshot.activatedBy(snapshot.sent) || len(snapshot.owed()) != 0 {
			t.Fatal("the equality schedule needs an activated head with its initial revision drained")
		}
		source := snapshot.source
		published := c.r.streamLastSeq(t)
		full := evidenceRun(queued)
		if full.ID != held.ID || full.Status != held.Status || full.Conclusion != held.Conclusion || !full.StartedAt.Equal(held.StartedAt) {
			t.Fatalf("the full webhook differs in known ordering fields: held %+v, incoming %+v", held, full)
		}
		if order := cievidence.CompareRun(held, full); order != cievidence.Equal {
			t.Fatalf("the full queued webhook compares %s, want Equal before metadata fill", order)
		}
		for _, what := range []string{"the metadata-only equal webhook", "its duplicate"} {
			observeEvidence(t, c.r.store, queued)
			after := c.r.snapshot(t, c.head)
			value := after.source
			if after.sourceSeq() != snapshot.sourceSeq() || value.Seq != source.Seq || !reflect.DeepEqual(value.Ledger, source.Ledger) ||
				len(after.owed()) != 0 || c.r.streamLastSeq(t) != published {
				t.Fatalf("%s changed source sequence %d to %d, ledger %+v to %+v, or revisions; want zero versions and revisions",
					what, snapshot.sourceSeq(), after.sourceSeq(), source.Ledger, value.Ledger)
			}
			if run := runIn(t, value, queued); !run.Held || !reflect.DeepEqual(run, held) || len(value.LastFull) != 0 ||
				len(value.LowerBounds) != 0 || !reflect.DeepEqual(value.Guards, source.Guards) ||
				liveGuard(t, value, queued) != guard || value.LegacyGuardAt != source.LegacyGuardAt {
				t.Fatalf("%s changed the held source, provenance or live guard: run %+v, retained %+v, bounds %+v, guards %+v",
					what, run, value.LastFull, value.LowerBounds, value.Guards)
			}
			if record := value.revisionRecord(); value.Complete || len(record.CheckRuns) != 0 {
				t.Fatalf("%s exposed a run without a prior full row: %+v", what, record)
			}
			if value.AskReason == "" || value.AskReason != source.AskReason {
				t.Fatalf("%s changed the read owed from %q to %q", what, source.AskReason, value.AskReason)
			}
			if check := c.record(t).Checks[queued.CheckName]; check.Status != "in_progress" || check.Conclusion != "" {
				t.Fatalf("%s removed the guarded projection: %+v", what, check)
			}
			assertEvidenceAsk(t, c.r.store, queued, true)
		}
	})
}
func TestARunOfUnknownAppIsLeftOutUntilAReadGivesItsApp(t *testing.T) {
	s, w, _ := evidenceRig(t)
	o := capturedEvidenceRun(t)
	app := o.AppID
	o.AppID = ""
	observeEvidence(t, s, o)
	v := evidenceOf(t, s, o)
	if len(v.revisionRecord().CheckRuns) != 0 || len(v.Record.CheckRuns) != 1 {
		t.Fatal("unknown App carried or run lost")
	}
	o.AppID = app
	answerEvidence(t, w, o, v.Seq, evidenceReadTime())
	v = evidenceOf(t, s, o)
	if len(v.revisionRecord().CheckRuns) != 1 || !v.Complete {
		t.Fatalf("read did not enrich run: %+v", v)
	}
}
func TestARunWithAnAppStillNeedsEveryRequiredField(t *testing.T) {
	for _, field := range []string{"slug", "name", "url", "suite", "status"} {
		t.Run(field, func(t *testing.T) {
			s, w, _ := evidenceRig(t)
			o := capturedEvidenceRun(t)
			full := o
			switch field {
			case "slug":
				o.AppSlug = ""
			case "name":
				o.CheckName = ""
			case "url":
				o.URL = ""
			case "suite":
				o.CheckSuiteID = ""
			case "status":
				o.Status = ""
			}
			observeEvidence(t, s, o)
			v := evidenceOf(t, s, o)
			if len(v.revisionRecord().CheckRuns) != 0 {
				t.Fatalf("run missing %s carried", field)
			}
			answerEvidence(t, w, full, v.Seq, evidenceReadTime())
			if len(evidenceOf(t, s, o).revisionRecord().CheckRuns) != 1 {
				t.Fatal("read did not fill required field")
			}
		})
	}
}

func TestConcurrentEvidenceWritersKeepEveryRun(t *testing.T) {
	s, w, _ := evidenceRig(t)
	o := capturedEvidenceRun(t)
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for i := range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			run := o
			run.CheckRunID += uint64(i)
			_, err := w.RecordRuns(t.Context(), []contracts.CIObservation{run})
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(evidenceOf(t, s, o).Record.CheckRuns) != 2 {
		t.Fatal("concurrent write lost run")
	}
}

func evidenceReadTime() time.Time { return time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC) }

// A change whose record would pass the record bound compressed is refused, and the record keeps
// every run it accepted before: 1,200 runs whose names are 512 random characters, which deflate
// shrinks to no less than about three quarters, pass 384 KiB compressed with no output to give way.
func TestAnEvidenceChangePastTheBoundKeepsEveryAcceptedRun(t *testing.T) {
	s, w, _ := evidenceRig(t)
	o := capturedEvidenceRun(t)
	observeEvidence(t, s, o)
	before := evidenceOf(t, s, o)
	random := rand.New(rand.NewPCG(8376, 4))
	runs := make([]contracts.CIObservation, 1200)
	for i := range runs {
		runs[i] = o
		runs[i].CheckRunID += uint64(i)
		runs[i].CheckName = randomText(random, 512)
	}
	if _, err := w.RecordRuns(t.Context(), runs); !errors.Is(err, bus.ErrTooLarge) {
		t.Fatalf("refusal=%v", err)
	}
	after := evidenceOf(t, s, o)
	if !reflect.DeepEqual(before, after) {
		t.Fatal("refused change lost accepted evidence")
	}
}

func TestTheEvidenceHeadFenceUsesTheWholeHeadFilter(t *testing.T) {
	s, _, _ := evidenceRig(t)
	o := capturedEvidenceRun(t)
	observed := make(chan *nats.Msg, 1)
	sub, err := s.evidence.Conn().ChanSubscribe("$KV."+cievidence.EvidenceBucketName+".>", observed)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	if err := s.evidence.Conn().FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	observeEvidence(t, s, o)
	msg := testwait.Receive(t, "the fenced source write", observed)
	if msg.Header.Get(jetstream.ExpectedLastSubjSeqSubjHeader) != evidenceFilter(evidenceHead(o)) ||
		msg.Header.Get(jetstream.ExpectedLastSubjSeqHeader) != "0" ||
		msg.Header.Get(jetstream.ExpectedStreamHeader) != "KV_"+cievidence.EvidenceBucketName {
		t.Fatalf("headers=%v", msg.Header)
	}
	for _, code := range []jetstream.ErrorCode{10071, 10164} {
		if !evidenceConflict(fmt.Errorf("wrapped: %w", &jetstream.APIError{ErrorCode: code})) {
			t.Fatalf("conflict %d missed", code)
		}
	}
	if evidenceConflict(&jetstream.APIError{ErrorCode: 10077}) || evidenceConflict(errors.New("wrong last sequence")) {
		t.Fatal("classified a non-conflict as a retry")
	}
}

// Every record an observation makes for a head the store holds no record of is not complete and
// asks a whole read, whatever the observation: a run at its first state, queued; a suite at its
// first, requested; a commit status read for a pull request, pending or success, though it carries
// its whole state, where one that names no pull request defers the read (ReadDeferred); and a
// workflow run's event of a suite, which names no pull request. No row's record holds a run or a
// status for a read, which asks by itself (askForHeldRuns), and the last row's write makes no pull
// request's record for the bridge to hold, so in each row the record's own making asks the read.
func TestEveryObservationCreatedHeadAsksARead(t *testing.T) {
	asksARead := func(t *testing.T, s *Store, o contracts.CIObservation) {
		t.Helper()
		v := evidenceOf(t, s, o)
		if v.Complete || v.holdsForRead() {
			t.Fatalf("the head's first record is complete %v and holds for a read %v, want it not complete with nothing held", v.Complete, v.holdsForRead())
		}
		assertEvidenceAsk(t, s, o, true)
	}
	t.Run("queued run", func(t *testing.T) {
		s, _, _ := evidenceRig(t)
		o := capturedEvidenceRun(t)
		o.Status, o.Conclusion = "queued", ""
		observeEvidence(t, s, o)
		asksARead(t, s, o)
	})
	t.Run("requested suite", func(t *testing.T) {
		s, _, _ := evidenceRig(t)
		o := capturedEvidenceRun(t)
		// The captured run's own suite, observed requested: the first event of a new head.
		suite := contracts.CIObservation{Owner: o.Owner, Repo: o.Repo, Number: o.Number, SHA: o.SHA, SuiteID: o.CheckSuiteID, AppID: o.AppID,
			Status: "requested", ObservedAt: o.StartedAt}
		if err := s.RecordSuite(t.Context(), suite); err != nil {
			t.Fatal(err)
		}
		asksARead(t, s, o)
	})
	for _, state := range []string{"pending", "success"} {
		t.Run(state+" status", func(t *testing.T) {
			s, w, _ := evidenceRig(t)
			o := capturedEvidenceRun(t)
			// Start from the success in contracts/testdata/github/175d7a859059de58dca3d18822fd5e9d42adcdbf/statuses.json;
			// only its state changes.
			data, err := os.ReadFile("../contracts/testdata/github/175d7a859059de58dca3d18822fd5e9d42adcdbf/statuses.json")
			if err != nil {
				t.Fatal(err)
			}
			var pages [][]map[string]any
			if err := json.Unmarshal(data, &pages); err != nil {
				t.Fatal(err)
			}
			st, ok := contracts.GithubStatusObservation(pages[0][0], o.Owner, o.Repo, o.Number, o.SHA)
			if !ok {
				t.Fatal("captured status did not map")
			}
			st.State = state
			if _, err := w.RecordStatus(t.Context(), st); err != nil {
				t.Fatal(err)
			}
			asksARead(t, s, o)
		})
	}
}

// A workflow run's event alone starts no series: the head's first check run or status starts it
// and asks the whole read, whose answer carries the event too, so a head GitHub sends nothing else
// of costs no read. On a series that exists the event is recorded, and asks no read of its own,
// also on a series that owes none.
func TestAWorkflowEventAloneStartsNoSeries(t *testing.T) {
	event := func(o contracts.CIObservation) contracts.CIObservation {
		return contracts.CIObservation{Owner: o.Owner, Repo: o.Repo, SHA: o.SHA, SuiteID: o.CheckSuiteID, WorkflowEvent: "pull_request"}
	}
	t.Run("the head's first event", func(t *testing.T) {
		s, _, _ := evidenceRig(t)
		o := capturedEvidenceRun(t)
		if err := s.RecordSuite(t.Context(), event(o)); err != nil {
			t.Fatal(err)
		}
		if v, _, err := s.readEvidence(t.Context(), evidenceHead(o)); err != nil || v.Seq != 0 {
			t.Fatalf("the event alone made the series %+v (%v), want none", v, err)
		}
		assertEvidenceAsk(t, s, o, false)
		observeEvidence(t, s, o)
		if v := evidenceOf(t, s, o); v.Seq == 0 || v.Record.CheckRuns[0].WorkflowEvent != "" {
			t.Fatalf("the check run after the event made %+v, want the series with no workflow event until the read", v)
		}
		assertEvidenceAsk(t, s, o, true)
	})
	t.Run("a head only the build before recorded", func(t *testing.T) {
		g, o := newLegacyGuardHead(t)
		if err := g.store.RecordSuite(t.Context(), event(o)); err != nil {
			t.Fatal(err)
		}
		if v, _, err := g.store.readEvidence(t.Context(), evidenceHead(o)); err != nil || v.Seq != 0 {
			t.Fatalf("the event alone bridged the build before's record into the series %+v (%v), want none", v, err)
		}
		assertEvidenceAsk(t, g.store, o, false)
	})
	t.Run("a series that owes no read", func(t *testing.T) {
		s, w, _ := evidenceRig(t)
		o := capturedEvidenceRun(t)
		if _, _, err := w.RecordAnswer(t.Context(), cievidence.ReadAnswer{Head: evidenceHead(o), Read: cievidence.ReadPoint{ReadAt: evidenceReadTime()}}); err != nil {
			t.Fatal(err)
		}
		assertEvidenceAsk(t, s, o, false)
		if err := s.RecordSuite(t.Context(), event(o)); err != nil {
			t.Fatal(err)
		}
		if suite := evidenceOf(t, s, o).Suites[o.CheckSuiteID]; suite.WorkflowEvent != "pull_request" {
			t.Fatalf("the event on a series that owes no read kept suite %+v, want its event recorded", suite)
		}
		assertEvidenceAsk(t, s, o, false)
	})
}

// The first write that names a pull request of a head whose read a `status` webhook deferred
// (ReadDeferred) asks that read, also where it changes nothing of the head's evidence record:
// Dispatch's read for the pull request finds the status the webhook gave, by the same creator, and
// no check run. The series then owes the same read, no longer deferred, the read request is
// written, and the pull request's record is made holding the status.
func TestAPullRequestsFirstWriteAsksTheDeferredReadThoughItChangesNothing(t *testing.T) {
	s, w, _ := evidenceRig(t)
	o := capturedEvidenceRun(t)
	webhook := contracts.StatusObservation{
		Owner: o.Owner, Repo: o.Repo, SHA: o.SHA, ID: "4021", Context: "ci/preview", State: "success", CreatedAt: "2026-12-01T09:58:00Z",
		URL: "https://ci.example.com/preview/4021", Description: "The preview build passed", CreatorLogin: "preview-bot[bot]", CreatorID: "41",
		Webhook: true,
	}
	if changed, err := recordStatus(t, s, webhook); err != nil || !changed {
		t.Fatalf("the webhook's status: changed %t, %v; want a change", changed, err)
	}
	deferred := evidenceOf(t, s, o)
	if !deferred.ReadDeferred || deferred.AskReason == "" {
		t.Fatalf("the webhook's status left the series owing %q, deferred %t; want a read deferred", deferred.AskReason, deferred.ReadDeferred)
	}
	assertEvidenceAsk(t, s, o, false)

	read := webhook
	read.Number, read.Webhook = o.Number, false
	if _, err := w.RecordStatus(t.Context(), read); err != nil {
		t.Fatal(err)
	}
	if owed := evidenceOf(t, s, o); owed.AskReason != deferred.AskReason || owed.ReadDeferred {
		t.Fatalf("Dispatch's read for pull request %s left the series owing %q, deferred %t; want %q, not deferred",
			o.Number, owed.AskReason, owed.ReadDeferred, deferred.AskReason)
	}
	assertEvidenceAsk(t, s, o, true)
	if got := getState(t, s, o.Owner, o.Repo, o.Number, o.SHA).Statuses[webhook.Context]; got.State != webhook.State || got.CreatedAt != webhook.CreatedAt {
		t.Fatalf("pull request %s's record holds %+v, want the webhook's success", o.Number, got)
	}
}

// A head whose series expires between a workflow event's first look and its fenced write, while a
// record the build before wrote stands, still gets no new series from the event: each fenced
// decision judges the head afresh, so the retry after the expiry bridges nothing.
func TestAWorkflowEventAloneStartsNoSeriesWhenItsSeriesExpiresMidWrite(t *testing.T) {
	r := newRevisionRig(t, evidenceBucketConfig())
	r.living(time.Second)
	o := capturedRunAt(t, "in_progress")
	observeEvidence(t, r.store, o)
	main := openStore(t, r.conn)
	if err := main.Record(t.Context(), capturedEvidenceRun(t)); err != nil {
		t.Fatal(err)
	}
	head := evidenceHead(o)
	testwait.Until(t, "the build before's completion to be there for the bridge", func() (int, bool) {
		records, err := r.store.headRecords(t.Context(), head)
		return len(records), err == nil && len(records) == 1 && records[0].Ext == nil
	})
	sweeper := r.skewed(t, 0)
	r.fence(r.store).beforeNext(func() error {
		r.awaitPast(t, sweeper, head)
		outcome, err := sweeper.expireHead(t.Context(), head)
		if err == nil && outcome != expiryWritten {
			t.Errorf("the sweep did not expire the series: %v", outcome)
		}
		return err
	})
	event := contracts.CIObservation{Owner: o.Owner, Repo: o.Repo, SHA: o.SHA, SuiteID: o.CheckSuiteID, WorkflowEvent: "pull_request"}
	if err := r.store.RecordSuite(t.Context(), event); err != nil {
		t.Fatal(err)
	}
	if snap := r.snapshot(t, head); snap.receipt == nil && snap.sourceAt != 0 {
		t.Fatalf("the event alone started a series %d asking %q after the old one expired", snap.source.Seq, snap.source.AskReason)
	}
}

func TestASuitesWorkflowEventJoinsARunThatStartedTheSeries(t *testing.T) {
	s, w, _ := evidenceRig(t)
	o := capturedEvidenceRun(t)
	suite := contracts.CIObservation{Owner: o.Owner, Repo: o.Repo, SHA: o.SHA, SuiteID: o.CheckSuiteID, WorkflowEvent: "pull_request"}
	observeEvidence(t, s, o)
	if _, err := w.RecordSuite(t.Context(), suite); err != nil {
		t.Fatal(err)
	}
	v := evidenceOf(t, s, o)
	if v.Record.CheckRuns[0].WorkflowEvent != "pull_request" {
		t.Fatalf("run=%+v", v.Record.CheckRuns[0])
	}
	if !v.settled() {
		t.Fatal("workflow-event metadata invented a holding suite")
	}
	before := v.Seq
	if _, err := w.RecordSuite(t.Context(), suite); err != nil {
		t.Fatal(err)
	}
	if evidenceOf(t, s, o).Seq != before {
		t.Fatal("equal workflow event committed")
	}
}

func TestAnEmptyReadAnswerIsCompleteAndAlwaysCommits(t *testing.T) {
	s, w, _ := evidenceRig(t)
	o := capturedEvidenceRun(t)
	answer := cievidence.ReadAnswer{Head: evidenceHead(o), Read: cievidence.ReadPoint{ReadAt: evidenceReadTime()}}
	// The first answer makes the head's record, with no observation before it.
	first, complete, err := w.RecordAnswer(t.Context(), answer)
	if err != nil {
		t.Fatal(err)
	}
	if !complete {
		t.Fatal("the answer that made the head's record left it not complete")
	}
	answer.Read.Boundary = first
	answer.Read.ReadAt = answer.Read.ReadAt.Add(time.Second)
	next, _, err := w.RecordAnswer(t.Context(), answer)
	if err != nil {
		t.Fatal(err)
	}
	v := evidenceOf(t, s, o)
	if !v.Complete || next <= first || v.Read.Boundary != first || !v.Read.ReadAt.Equal(answer.Read.ReadAt) {
		t.Fatalf("value=%+v first=%d next=%d", v, first, next)
	}
	// A whole answer is GitHub's state of the head: neither answer asks a read, the first for
	// having made the record no more than the second.
	assertEvidenceAsk(t, s, o, false)
}

type evidenceRaceJS struct {
	jetstream.JetStream
	before func()
	once   sync.Once
	calls  int
}

func (js *evidenceRaceJS) PublishMsg(ctx context.Context, msg *nats.Msg, opts ...jetstream.PublishOpt) (*jetstream.PubAck, error) {
	js.calls++
	js.once.Do(js.before)
	return js.JetStream.PublishMsg(ctx, msg, opts...)
}

func TestAnEvidenceWriterRereadsAfterARealHeadFenceConflict(t *testing.T) {
	s, w, _ := evidenceRig(t)
	o := capturedEvidenceRun(t)
	racing := &evidenceRaceJS{JetStream: s.evidence.Streams(), before: func() {
		other := o
		other.CheckRunID++
		if _, err := w.RecordRuns(t.Context(), []contracts.CIObservation{other}); err != nil {
			t.Fatal(err)
		}
	}}
	s.evidence = bus.NewKeyValue(s.evidence.Legacy(), s.evidence.WatchHandle(), racing)
	observeEvidence(t, s, o)
	if racing.calls != 2 || len(evidenceOf(t, s, o).Record.CheckRuns) != 2 {
		t.Fatalf("publishes=%d, wanted one refused fence and its reread", racing.calls)
	}
}

func TestEvidenceSequenceUsesTheStoreClock(t *testing.T) {
	s, _, _ := evidenceRig(t)
	fake := standingFake()
	s.clock = stampsOn(t, fake)
	o := capturedEvidenceRun(t)
	o.Status, o.Conclusion = "queued", ""
	observeEvidence(t, s, o)
	first := evidenceOf(t, s, o).Seq
	if first != uint64(fake.Now().UnixMicro()) {
		t.Fatalf("first sequence=%d, clock=%d", first, fake.Now().UnixMicro())
	}
	o.Status = "in_progress"
	observeEvidence(t, s, o)
	next := evidenceOf(t, s, o).Seq
	if next != first+1 {
		t.Fatalf("standing clock sequence=%d, want %d", next, first+1)
	}
	fake.Advance(time.Second)
	o.Status, o.Conclusion = "completed", "success"
	observeEvidence(t, s, o)
	if got := evidenceOf(t, s, o).Seq; got != uint64(fake.Now().UnixMicro()) {
		t.Fatalf("advanced clock sequence=%d, want %d", got, fake.Now().UnixMicro())
	}
}

func TestAnEqualReadEnrichesFieldsWithoutRegressingItsReadTime(t *testing.T) {
	s, w, _ := evidenceRig(t)
	o := capturedEvidenceRun(t)
	observeEvidence(t, s, o)
	boundary := evidenceOf(t, s, o).Seq
	o.AppSlug = "later-read"
	answerEvidence(t, w, o, boundary, evidenceReadTime().Add(time.Second))
	before := evidenceOf(t, s, o)
	if before.Record.CheckRuns[0].AppSlug != o.AppSlug {
		t.Fatal("equal read did not supply metadata")
	}
	o.AppSlug = "older-read"
	answerEvidence(t, w, o, boundary, evidenceReadTime())
	after := evidenceOf(t, s, o)
	if !reflect.DeepEqual(before.Record, after.Record) || !before.Read.ReadAt.Equal(after.Read.ReadAt) {
		t.Fatal("older equal read replaced newer metadata")
	}
}

func TestAnOlderDifferentReadCannotReplaceAnEqualNewerRead(t *testing.T) {
	s, w, _ := evidenceRig(t)
	o := capturedEvidenceRun(t)
	observeEvidence(t, s, o)
	boundary := evidenceOf(t, s, o).Seq
	answerEvidence(t, w, o, boundary, evidenceReadTime().Add(time.Second))
	o.Conclusion = "failure"
	answerEvidence(t, w, o, boundary, evidenceReadTime())
	if run := evidenceOf(t, s, o).Record.CheckRuns[0]; run.Unresolved || run.Conclusion != cievidence.ConclusionSuccess {
		t.Fatalf("older read replaced a newer equal read: %+v", run)
	}
}
