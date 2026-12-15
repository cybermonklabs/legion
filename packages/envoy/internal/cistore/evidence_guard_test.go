package cistore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// guardRig is a bridgeRig for the rows of the unresolved-run guard (evidence_guard.go): the
// publisher and the logger of this build's summary passes, the log the rig's store and Dispatch's
// writer write, and how many read answers it gave, so each later one reads later.
type guardRig struct {
	*bridgeRig
	pub    *recPub
	logger *logging.Logger
	logs   *logtest.Buffer
	reads  int
	loop   *RevisionLoop
}

func newGuardRig(t *testing.T) *guardRig {
	t.Helper()
	g := &guardRig{bridgeRig: newBridgeRig(t), pub: &recPub{}, logger: logging.New("test"), logs: &logtest.Buffer{}}
	g.store.logger = logging.NewWithWriter("test", g.logs)
	g.writer.store.logger = g.store.logger
	return g
}

// assertGuardStats reads a servable watcher caught up with the bucket, not a handler's memory.
func (g *guardRig) assertGuardStats(t *testing.T, want LegacyGuardStats) {
	t.Helper()
	if g.loop == nil {
		ctx, cancel := context.WithCancel(context.Background())
		loop, err := StartRevisionLoop(ctx, g.store, RevisionLoopConfig{Clock: g.fake})
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		g.loop = loop
		t.Cleanup(func() {
			cancel()
			testwait.Receive(t, "the guard statistics loop to stop", loop.Done())
		})
	}
	if err := g.loop.watcher.WaitComplete(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	if progress, err := g.loop.watcher.WaitCaughtUp(testwait.Context(t), segmentCatchUp); err != nil || !progress.CaughtUp {
		t.Fatalf("the guard watcher did not catch up: %+v, %v", progress, err)
	}
	if got, ok := g.loop.LegacyGuardStats(); !ok || got != want {
		t.Fatalf("legacy guard statistics = %+v, servable %t; want %+v", got, ok, want)
	}
}

// failedAndLate is the captured run 3001 (capturedEvidenceRun) completed failure, the conclusion
// its App changed it to, and late, the stale delivery of its first conclusion, success.
func failedAndLate(t *testing.T) (failed, late contracts.CIObservation) {
	t.Helper()
	failed = capturedEvidenceRun(t)
	failed.Conclusion = "failure"
	late = failed
	late.Conclusion = "success"
	return failed, late
}

// keyOf is the key of the pull request's record o names.
func keyOf(o contracts.CIObservation) string {
	return Key(o.Owner, o.Repo, o.Number, o.SHA)
}

// record is the pull request's record o names, as the bucket holds it.
func (g *guardRig) record(t *testing.T, o contracts.CIObservation) State {
	t.Helper()
	return getState(t, g.store, o.Owner, o.Repo, o.Number, o.SHA)
}

// settle runs one summary pass of the rig's store over the record o names (settleNow).
func (g *guardRig) settle(t *testing.T, o contracts.CIObservation) []Summary {
	t.Helper()
	return g.settleNow(t, g.pub, g.logger, keyOf(o))
}

// settleNothing fails t unless this build's pass over the record o names publishes nothing.
func (g *guardRig) settleNothing(t *testing.T, o contracts.CIObservation, what string) {
	t.Helper()
	if settlements := g.settle(t, o); len(settlements) != 0 {
		t.Fatalf("%s: the pass published %+v, want nothing", what, settlements)
	}
}

// unresolvedAfterPublishedFailure is the ci-fold model's anUnresolvedRunAfterAPublishedFailure:
// failed completes, this build's pass publishes it, and late, a stale success of the same run, makes
// it unresolved, so the record projects it in progress with no conclusion and its marker names it.
// It answers the failure's settlement.
func (g *guardRig) unresolvedAfterPublishedFailure(t *testing.T, failed, late contracts.CIObservation) Summary {
	t.Helper()
	observeEvidence(t, g.store, failed)
	settled := onlySettlement(t, g.settle(t, failed), "the failure")
	if run := runOf(t, settled, failed.CheckName); run.ID != failed.CheckRunID || run.Conclusion != "failure" {
		t.Fatalf("the first settlement is not run %d's failure: %+v", failed.CheckRunID, settled)
	}
	observeEvidence(t, g.store, late)
	g.assertMasked(t, failed, failed.CheckName, failed.CheckRunID)
	return settled
}

// assertMasked fails t unless the record o names projects name in progress with no conclusion and
// its marker names exactly ids.
func (g *guardRig) assertMasked(t *testing.T, o contracts.CIObservation, name string, ids ...uint64) {
	t.Helper()
	st := g.record(t, o)
	if check := st.Checks[name]; check.Status != "in_progress" || check.Conclusion != "" || settlementReady(st) {
		t.Fatalf("the record projects %s as %+v, ready %t; want it in progress with no conclusion", name, check, settlementReady(st))
	}
	if got := markerOf(st); !slices.Equal(got, ids) {
		t.Fatalf("the record's marker is %v, want %v", got, ids)
	}
}

// markerOf is the check-run ids st's marker names (RecordExt.UnresolvedRuns), nil where it names
// none.
func markerOf(st State) []uint64 {
	if st.Ext == nil {
		return nil
	}
	var ids []uint64
	for _, id := range st.Ext.UnresolvedRuns {
		ids = append(ids, uint64(id))
	}
	return ids
}

// legacyWrite is the build before's fold of o into the pull request's record it names (mainFold),
// which drops Ext and stamps schema 1.
func (g *guardRig) legacyWrite(t *testing.T, o contracts.CIObservation) {
	t.Helper()
	if err := g.mainFold(t).Record(t.Context(), o); err != nil {
		t.Fatal(err)
	}
	g.assertLegacy(t, keyOf(o))
}

// legacyStatus is the build before's fold of a commit status of o's head into o's pull request's
// record (mainFold): a write that changes no check of it, and drops Ext all the same.
func (g *guardRig) legacyStatus(t *testing.T, o contracts.CIObservation) {
	t.Helper()
	if _, err := g.mainFold(t).recordStatus(t.Context(), capturedStatus(t, "175d7a859059de58dca3d18822fd5e9d42adcdbf", o)); err != nil {
		t.Fatal(err)
	}
	g.assertLegacy(t, keyOf(o))
}

// assertLegacy fails t unless key's record is stored as the build before stores one: no ext, and
// schema 1.
func (g *guardRig) assertLegacy(t *testing.T, key string) {
	t.Helper()
	_, wire, _ := storedRaw(t, g.store, key)
	if _, ok := wire["ext"]; ok || string(wire["schema"]) != "1" {
		t.Fatalf("the build before's write stored ext %s and schema %s, want no ext and schema 1", wire["ext"], wire["schema"])
	}
}

// expiryPath is one way a head's evidence record expires while its pull request's record stays:
// the sweep's receipt once the series is due, its last change evidenceLifetime past on the stream
// leader's clock; or the bucket's backstop, which removes every value of the head past its physical
// MaxAge. Either moves the rig's clock past the lifetime it takes.
type expiryPath struct {
	name   string
	expire func(t *testing.T, g *guardRig, head cievidence.Head)
}

var expiryPaths = []expiryPath{
	{"the 7-day sweep's receipt", func(t *testing.T, g *guardRig, head cievidence.Head) {
		t.Helper()
		g.fake.Advance(evidenceLifetime)
		sweeper := openStore(t, g.conn, WithEvidenceBucket(g.handle), WithClock(clocktest.WithNow(clock.Real(), func() time.Time { return time.Now().Add(evidenceLifetime) })))
		if outcome, err := sweeper.expireHead(testwait.Context(t), head); err != nil || outcome != expiryWritten {
			t.Fatalf("the sweep of the due series answered %v, %v; want its receipt written", outcome, err)
		}
		if snap, err := g.store.readHead(t.Context(), head); err != nil || snap.receipt == nil {
			t.Fatalf("the head holds no expiry receipt: %v", err)
		}
	}},
	{"the 8-day purge", func(t *testing.T, g *guardRig, head cievidence.Head) {
		t.Helper()
		g.fake.Advance(EvidenceBucketConfig().TTL)
		g.expireEvidence(t)
	}},
}

// expire expires o's head's evidence record by path, failing t unless the head then holds none.
func (g *guardRig) expire(t *testing.T, path expiryPath, o contracts.CIObservation) {
	t.Helper()
	path.expire(t, g, evidenceHeadOf(o))
	if value, _, err := g.store.readEvidence(t.Context(), evidenceHeadOf(o)); err != nil || value.Seq != 0 {
		t.Fatalf("the evidence record did not expire: %+v, %v", value, err)
	}
}

// discharge is Dispatch's delete of the read request of o's head at the revision it listed, as it
// deletes one it answered, so that a request standing after a later step is that step's.
func (g *guardRig) discharge(t *testing.T, o contracts.CIObservation) {
	t.Helper()
	head := evidenceHeadOf(o)
	doneAsking(t, g.writer, head, listedAsk(t, g.writer, head))
	assertEvidenceAsk(t, g.store, o, false)
}

// readPoint is the read point of the rig's next read answer at boundary, read a second after the
// one before it.
func (g *guardRig) readPoint(boundary uint64) cievidence.ReadPoint {
	g.reads++
	return cievidence.ReadPoint{Boundary: boundary, ReadAt: evidenceReadTime().Add(time.Duration(g.reads) * time.Second)}
}

// readAnswer is the answer of a read of head at boundary that returned runs whole.
func (g *guardRig) readAnswer(head cievidence.Head, boundary uint64, runs ...contracts.CIObservation) cievidence.ReadAnswer {
	answer := cievidence.ReadAnswer{Head: head, Read: g.readPoint(boundary)}
	for _, run := range runs {
		answer.CheckRuns = append(answer.CheckRuns, evidenceRun(run))
	}
	return answer
}

// answer is Dispatch's whole read answer of head at boundary, which returned runs (RecordAnswer).
func (g *guardRig) answer(t *testing.T, head cievidence.Head, boundary uint64, runs ...contracts.CIObservation) {
	t.Helper()
	if _, _, err := g.writer.RecordAnswer(t.Context(), g.readAnswer(head, boundary, runs...)); err != nil {
		t.Fatal(err)
	}
}

// partialCause is the cause of the rig's partial answers (RecordPartialAnswer).
const partialCause = "the head's statuses list was not read: GitHub answered 403"

// partial is Dispatch's answer of head at boundary that read runs whole and its statuses not
// (RecordPartialAnswer).
func (g *guardRig) partial(t *testing.T, head cievidence.Head, boundary uint64, runs ...contracts.CIObservation) {
	t.Helper()
	if _, err := g.writer.RecordPartialAnswer(t.Context(), g.readAnswer(head, boundary, runs...), partialCause); err != nil {
		t.Fatal(err)
	}
}

// unreadable is Dispatch's answer of head at boundary that GitHub refused (RecordUnreadable).
func (g *guardRig) unreadable(t *testing.T, head cievidence.Head, boundary uint64) {
	t.Helper()
	if _, err := g.writer.RecordUnreadable(t.Context(), head, boundary, "GitHub answered 404 Not Found"); err != nil {
		t.Fatal(err)
	}
}

// runIn is value's run of o, failing t where it holds none.
func runIn(t *testing.T, value evidenceValue, o contracts.CIObservation) cievidence.CheckRun {
	t.Helper()
	i := value.runIndex(int64(o.CheckRunID))
	if i < 0 {
		t.Fatalf("the evidence record holds no run %d: %+v", o.CheckRunID, value.Record.CheckRuns)
	}
	return value.Record.CheckRuns[i]
}

// liveGuard is value's guard of o's run, failing t unless it is live.
func liveGuard(t *testing.T, value evidenceValue, o contracts.CIObservation) runGuard {
	t.Helper()
	guard, ok := value.Guards[int64(o.CheckRunID)]
	if !ok || !guard.live() {
		t.Fatalf("the evidence record holds no live guard of run %d: %+v", o.CheckRunID, value.Guards)
	}
	return guard
}

// seededLines is each line the rig's store and writer logged of a guard episode's start.
func (g *guardRig) seededLines() []map[string]any {
	return loggedLines(g.logs, "ci legacy guard seeded")
}

// assertSeeded fails t unless the rig logged n lines of guards' and holds' episodes, the last of o's
// head, of series, for reason. A line dating an unresolved run is no guard's: row (g) of
// TestAHiddenLowerRunHoldsASkippedCheck counts those.
func (g *guardRig) assertSeeded(t *testing.T, n int, o contracts.CIObservation, series, reason string) {
	t.Helper()
	lines := slices.DeleteFunc(g.seededLines(), func(line map[string]any) bool { return line["reason"] == heldUnresolved })
	if len(lines) != n {
		t.Fatalf("%d lines logged a guard episode, want %d:\n%s", len(lines), n, g.logs.String())
	}
	if n == 0 {
		return
	}
	last := lines[n-1]
	if last["repo"] != o.Owner+"/"+o.Repo || last["sha"] != o.SHA || last["series"] != series || last["reason"] != reason || last["level"] != "INFO" {
		t.Fatalf("the guard line %v is not of %s/%s@%s series %s for %q", last, o.Owner, o.Repo, o.SHA, series, reason)
	}
}

// assertActionable fails t unless value's head holds a live guard and is actionable: its episode
// begun at the rig's clock or before, not LegacyGuardUnreadable, and owing a read.
func assertActionable(t *testing.T, value evidenceValue) {
	t.Helper()
	if !value.hasLiveGuard() || value.LegacyGuardAt <= 0 || value.LegacyGuardUnreadable || value.AskReason == "" {
		t.Fatalf("the head is not an actionable guarded head: guards %+v, at %d, unreadable %t, asking %q",
			value.Guards, value.LegacyGuardAt, value.LegacyGuardUnreadable, value.AskReason)
	}
}

// A run left unresolved while its pull request's record outlives the head's evidence is never
// passed by a write of the build before (mainFold, which stores no ext and schema 1) or by a late
// completion after the expiry: this build guards every run of a record the build before wrote last
// where the head has no active evidence (Option X), and every run a record's marker names, until a
// read returns it. The rows of ce-v-legacy-unresolved-recovery:
//
//	(a) a write of the build before after the expiry, by the sweep's receipt and by the purge,
//	    which leaves the run's entry in progress, then a stale completion delivered to this build;
//	(b) a write of the build before before the expiry, with no write of this build between;
//	(c) a rollback write after the expiry, this build's projection after it, and a second expiry
//	    before a read begun between them answers;
//	(d) Residual A: a failure never published, its stale success written by the build before;
//	(e) Residual B: a shared name whose lower-id failure the build before's write drops with
//	    other_runs, and the live projection of a shared name;
//	(f) the publish gate over the build before's completion while evidence holds the run
//	    unresolved or guarded;
//	(g) the read answers that leave a guard and those that clear it, with the request each leaves;
//	(h) heads Option X does not touch;
//	(i) a display, an entry in progress with no conclusion, against a known run and an unknown one
//	    (testDisplays); the queued-run rows of
//	    TestAHoldBridgedPastTheBoundaryKeepsTheRequestUntilAWholeAnswerEndsIt stand unchanged;
//	(j) the reads and observations that confirm or replace a display's held lower bound, and those
//	    that do not (testLowerBounds);
//	(k) TestACarriedRevisionRunStaysInSubsequentRevisionsUntilAFullRead and the carried rows of
//	    TestEveryEvidenceValueStaysWithinItsSizedBound.
func TestALegacyWriteAfterEvidenceExpiryCannotResolveAnUnresolvedRun(t *testing.T) {
	for _, path := range expiryPaths {
		t.Run("(a) a write of the build before after expiry by "+path.name, func(t *testing.T) {
			g := newGuardRig(t)
			failed, late := failedAndLate(t)
			settled := g.unresolvedAfterPublishedFailure(t, failed, late)
			g.expire(t, path, failed)
			g.legacyStatus(t, failed)
			if check := g.record(t, failed).Checks[failed.CheckName]; check.Status != "in_progress" {
				t.Fatalf("the build before's write moved the run's entry: %+v", check)
			}
			g.discharge(t, failed)
			observeEvidence(t, g.store, late)
			g.settleNothing(t, failed, "the stale completion after the build before's write")
			value := evidenceOf(t, g.store, failed)
			if guard := liveGuard(t, value, failed); guard.Seq != value.Seq || !runIn(t, value, failed).Unresolved {
				t.Fatalf("Option X guarded run %d at %d, unresolved %t; want it guarded at the new series' %d and the stale completion unresolved",
					failed.CheckRunID, guard.Seq, runIn(t, value, failed).Unresolved, value.Seq)
			}
			if value.LegacyGuardAt != g.fake.Now().UnixNano() {
				t.Fatalf("the guard episode began at %d, want the rig's %d", value.LegacyGuardAt, g.fake.Now().UnixNano())
			}
			assertActionable(t, value)
			assertEvidenceAsk(t, g.store, failed, true)
			g.assertSeeded(t, 1, failed, value.Series, guardByLegacyRecord)
			g.assertMasked(t, failed, failed.CheckName, failed.CheckRunID)
			if st := g.record(t, failed); st.Generation <= settled.Generation {
				t.Fatalf("the record's generation %d is not past the failure's %d", st.Generation, settled.Generation)
			}
		})
	}

	t.Run("(b) a write of the build before before expiry", func(t *testing.T) {
		g := newGuardRig(t)
		failed, late := failedAndLate(t)
		g.unresolvedAfterPublishedFailure(t, failed, late)
		g.legacyWrite(t, late)
		if check := g.record(t, failed).Checks[failed.CheckName]; check.Status != "completed" || check.Conclusion != "success" {
			t.Fatalf("the build before's write of the stale success left %+v, want it completed success", check)
		}
		if !runIn(t, evidenceOf(t, g.store, failed), failed).Unresolved {
			t.Fatal("the evidence record no longer holds the run unresolved")
		}
		g.expire(t, expiryPaths[1], failed)
		g.discharge(t, failed)
		observeEvidence(t, g.store, late)
		value := evidenceOf(t, g.store, failed)
		if guard := liveGuard(t, value, failed); guard.Seq != value.Seq || !runIn(t, value, failed).Unresolved {
			t.Fatalf("Option X guarded run %d at %d, unresolved %t, want it guarded at %d and unresolved", failed.CheckRunID, guard.Seq, runIn(t, value, failed).Unresolved, value.Seq)
		}
		assertEvidenceAsk(t, g.store, failed, true)
		g.assertSeeded(t, 1, failed, value.Series, guardByLegacyRecord)
		g.assertMasked(t, failed, failed.CheckName, failed.CheckRunID)
		g.settleNothing(t, failed, "the stale completion after the expiry")
	})

	for _, path := range expiryPaths {
		t.Run("(c) a rollback write, this build's projection and a second expiry by "+path.name, func(t *testing.T) {
			g := newGuardRig(t)
			failed, late := failedAndLate(t)
			g.unresolvedAfterPublishedFailure(t, failed, late)
			g.expire(t, path, failed)
			g.legacyWrite(t, late)
			// This build's pass bridges the record the rollback wrote: a series of its own, the run
			// guarded and projected in progress, and its marker written back.
			g.settleNothing(t, failed, "this build's pass after the rollback")
			second := evidenceOf(t, g.store, failed)
			liveGuard(t, second, failed)
			g.assertMasked(t, failed, failed.CheckName, failed.CheckRunID)
			// A read begins, and the series expires before it answers.
			boundary := boundaryOf(t, g.writer, evidenceHeadOf(failed))
			g.discharge(t, failed)
			g.expire(t, path, failed)
			g.answer(t, evidenceHeadOf(failed), boundary, failed)
			third := evidenceOf(t, g.store, failed)
			guard := liveGuard(t, third, failed)
			if third.Series == second.Series || guard.Seq != third.Seq || guard.Seq <= boundary {
				t.Fatalf("the marker re-stamped run %d's guard at %d in series %s, want it at the new series' %d, above the read's boundary %d",
					failed.CheckRunID, guard.Seq, third.Series, third.Seq, boundary)
			}
			assertActionable(t, third)
			assertEvidenceAsk(t, g.store, failed, true)
			g.assertSeeded(t, 2, failed, third.Series, guardByMarker)
			g.settleNothing(t, failed, "the pass after the old read's answer")
			observeEvidence(t, g.store, late)
			if !runIn(t, evidenceOf(t, g.store, failed), failed).Unresolved {
				t.Fatal("the stale completion after the old read's answer left the guarded run resolved")
			}
			g.settleNothing(t, failed, "the stale completion after the second expiry")
		})
	}

	t.Run("(d) Residual A: a failure never published", func(t *testing.T) {
		g := newGuardRig(t)
		failed, late := failedAndLate(t)
		observeEvidence(t, g.store, failed)
		observeEvidence(t, g.store, late)
		g.assertMasked(t, failed, failed.CheckName, failed.CheckRunID)
		g.expire(t, expiryPaths[1], failed)
		g.legacyWrite(t, late)
		if st := g.record(t, failed); st.EmittedCount != 0 || st.Checks[failed.CheckName].Status != "completed" || st.Checks[failed.CheckName].Conclusion != "success" {
			t.Fatalf("the build before's equal-time write left %+v, want run %d completed success, never emitted", st, failed.CheckRunID)
		}
		g.discharge(t, failed)
		g.settleNothing(t, failed, "the pass over the build before's stale success")
		g.settleNothing(t, failed, "the pass after the bridge, still before a qualifying read")
		value := evidenceOf(t, g.store, failed)
		if guard := liveGuard(t, value, failed); guard.Seq != value.Seq || runIn(t, value, failed).Conclusion != cievidence.ConclusionSuccess {
			t.Fatalf("Option X guarded run %d at %d, want the completed legacy run guarded at %d: %+v", failed.CheckRunID, guard.Seq, value.Seq, runIn(t, value, failed))
		}
		assertEvidenceAsk(t, g.store, failed, true)
		g.assertMasked(t, failed, failed.CheckName, failed.CheckRunID)
		g.answer(t, evidenceHeadOf(failed), value.Seq, failed)
		read := evidenceOf(t, g.store, failed)
		if run := runIn(t, read, failed); run.Conclusion != cievidence.ConclusionFailure || run.Unresolved || read.hasLiveGuard() || read.LegacyGuardAt != 0 {
			t.Fatalf("the qualifying read left %+v with guards %+v at %d, want the failure taken and no live guard", run, read.Guards, read.LegacyGuardAt)
		}
		observeEvidence(t, g.store, failed)
		settled := onlySettlement(t, g.settle(t, failed), "the named write after the read")
		if run := runOf(t, settled, failed.CheckName); run.ID != failed.CheckRunID || run.Conclusion != "failure" {
			t.Fatalf("the settlement after the read is %+v, want run %d's failure", settled, failed.CheckRunID)
		}
		for _, settlement := range settlementsOf(t, g.pub.all()) {
			if slices.Contains(settlement.Passed.Checks, failed.CheckName) {
				t.Fatalf("a settlement passed run %d: %+v", failed.CheckRunID, settlement)
			}
		}
	})

	t.Run("(e) Residual B: a shared name's lower-id failure the build before dropped", func(t *testing.T) {
		g := newGuardRig(t)
		low, high := sharedRun(t, sharedAppA, 100, "failure"), sharedRun(t, sharedAppB, 200, "success")
		observeEvidence(t, g.store, low)
		onlySettlement(t, g.settle(t, low), "App A's failure")
		observeEvidence(t, g.store, high)
		failedAt := onlySettlement(t, g.settle(t, low), "App B's pass beside App A's failure")
		if !slices.Contains(failedAt.Failed.Checks, low.CheckName) || runOf(t, failedAt, low.CheckName).ID != 200 {
			t.Fatalf("the name did not settle failed at run 200: %+v", failedAt)
		}
		g.expire(t, expiryPaths[1], low)
		g.legacyStatus(t, low)
		if st := g.record(t, low); st.Ext != nil || st.Checks[low.CheckName].CheckRunID != 200 || st.Checks[low.CheckName].Conclusion != "success" {
			t.Fatalf("the build before's write left %+v, want App B's pass alone and no other_runs", st)
		}
		g.discharge(t, low)
		g.settleNothing(t, low, "the pass over App B's pass alone")
		g.settleNothing(t, low, "the pass after the bridge, still before a whole read")
		value := evidenceOf(t, g.store, low)
		liveGuard(t, value, high)
		if value.runIndex(100) >= 0 {
			t.Fatalf("the evidence record holds App A's run the build before dropped: %+v", value.Record.CheckRuns)
		}
		assertEvidenceAsk(t, g.store, low, true)
		g.assertMasked(t, low, low.CheckName, 200)
		g.answer(t, evidenceHeadOf(low), value.Seq, low, high)
		if read := evidenceOf(t, g.store, low); read.hasLiveGuard() || runIn(t, read, low).Conclusion != cievidence.ConclusionFailure {
			t.Fatalf("the whole read left guards %+v and App A's run %+v, want the guard cleared and the failure restored", read.Guards, runIn(t, read, low))
		}
		observeEvidence(t, g.store, high)
		settled := onlySettlement(t, g.settle(t, low), "the named write after the whole read")
		if !slices.Contains(settled.Failed.Checks, low.CheckName) || runOf(t, settled, low.CheckName).ID != 200 || settled.Generation <= failedAt.Generation {
			t.Fatalf("the settlement after the read %+v is not the name failed at run 200 past generation %d", settled, failedAt.Generation)
		}
	})

	t.Run("(e) the live projection of a shared name", func(t *testing.T) {
		g := newGuardRig(t)
		low, high := sharedRun(t, sharedAppA, 100, "failure"), sharedRun(t, sharedAppB, 200, "success")
		observeEvidence(t, g.store, low)
		observeEvidence(t, g.store, high)
		onlySettlement(t, g.settle(t, low), "the shared name")
		stale := low
		stale.Conclusion = "success"
		observeEvidence(t, g.store, stale)
		if !runIn(t, evidenceOf(t, g.store, low), low).Unresolved {
			t.Fatal("App A's stale success left run 100 resolved")
		}
		// Run 200, the name's run of highest id, is resolved; App A's newest run of the name is not.
		g.assertMasked(t, low, low.CheckName, 100)
		if st := g.record(t, low); st.Checks[low.CheckName].CheckRunID != 200 || len(st.Ext.OtherRuns) != 1 || st.Ext.OtherRuns[0].Status != "in_progress" || st.Ext.OtherRuns[0].Conclusion != "" {
			t.Fatalf("the record keeps %+v beside the name, want run 200's entry and App A's run in progress", st)
		}
		g.settleNothing(t, low, "the shared name while App A's run is unresolved")
		// After the expiry the marker guards App A's run, and the name's entry stays in progress.
		g.expire(t, expiryPaths[1], low)
		observeEvidence(t, g.store, high)
		value := evidenceOf(t, g.store, low)
		liveGuard(t, value, low)
		if value.guarded(200) {
			t.Fatal("the marker guarded run 200, which it does not name")
		}
		g.assertMasked(t, low, low.CheckName, 100)
		g.settleNothing(t, low, "the shared name while App A's run is guarded")
	})

	t.Run("(f) the publish gate over the build before's completion of an unresolved run", func(t *testing.T) {
		g := newGuardRig(t)
		failed, late := failedAndLate(t)
		g.unresolvedAfterPublishedFailure(t, failed, late)
		g.legacyWrite(t, late)
		before := evidenceOf(t, g.store, failed)
		if !before.accountsFor(g.record(t, failed)) {
			t.Fatal("the evidence record does not account for the build before's write, so the gate would not be what holds")
		}
		g.settleNothing(t, failed, "the pass over the build before's completion")
		if after := evidenceOf(t, g.store, failed); after.Seq != before.Seq {
			t.Fatalf("the gate's write committed evidence %d over %d, want none", after.Seq, before.Seq)
		}
		g.assertMasked(t, failed, failed.CheckName, failed.CheckRunID)
	})

	t.Run("(f) the publish gate over the build before's completion of a guarded run", func(t *testing.T) {
		g := newGuardRig(t)
		_, late := failedAndLate(t)
		g.legacyWrite(t, late)
		g.settleNothing(t, late, "the pass that guards the build before's run")
		before := evidenceOf(t, g.store, late)
		liveGuard(t, before, late)
		if runIn(t, before, late).Unresolved {
			t.Fatal("the bridge left the guarded run unresolved, so the gate would not be what holds a guarded run")
		}
		g.legacyWrite(t, late)
		if !before.accountsFor(g.record(t, late)) || before.Seq == 0 {
			t.Fatal("the active evidence record does not account for the build before's write, so the gate would not be what holds")
		}
		g.settleNothing(t, late, "the pass over the build before's completion of a guarded run")
		if after := evidenceOf(t, g.store, late); after.Seq != before.Seq {
			t.Fatalf("the gate's write committed evidence %d over %d, want none", after.Seq, before.Seq)
		}
		g.assertMasked(t, late, late.CheckName, late.CheckRunID)
	})

	t.Run("(g) the answers that leave a guard and those that clear it", func(t *testing.T) {
		testGuardAnswers(t)
	})

	t.Run("(h) a record of this build after expiry takes no guard", func(t *testing.T) {
		g := newGuardRig(t)
		failed, _ := failedAndLate(t)
		observeEvidence(t, g.store, failed)
		onlySettlement(t, g.settle(t, failed), "the failure")
		if st := g.record(t, failed); st.Ext == nil || st.Ext.UnresolvedRuns != nil {
			t.Fatalf("this build's record holds Ext %+v, want one with no marker", st.Ext)
		}
		g.expire(t, expiryPaths[1], failed)
		observeEvidence(t, g.store, failed)
		value := evidenceOf(t, g.store, failed)
		if len(value.Guards) != 0 || value.LegacyGuardAt != 0 || value.LegacyGuardUnreadable {
			t.Fatalf("a record of this build with no marker guarded %+v at %d", value.Guards, value.LegacyGuardAt)
		}
		g.assertSeeded(t, 0, failed, "", "")
		g.assertGuardStats(t, LegacyGuardStats{})
	})

	t.Run("(h) a write of the build before beside active evidence takes no guard", func(t *testing.T) {
		g := newGuardRig(t)
		failed, _ := failedAndLate(t)
		observeEvidence(t, g.store, failed)
		onlySettlement(t, g.settle(t, failed), "the failure")
		g.legacyStatus(t, failed)
		if rewritten, err := g.store.bridgeBeforeClaim(keyOf(failed)); err != nil || !rewritten {
			t.Fatalf("the pass did not bridge the build before's status: %t, %v", rewritten, err)
		}
		value := evidenceOf(t, g.store, failed)
		if len(value.Guards) != 0 || value.LegacyGuardAt != 0 || value.LegacyGuardUnreadable {
			t.Fatalf("a record the build before wrote beside active evidence guarded %+v at %d", value.Guards, value.LegacyGuardAt)
		}
		g.assertSeeded(t, 0, failed, "", "")
		g.assertGuardStats(t, LegacyGuardStats{})
	})

	t.Run("(i) displays against a known run and an unknown one", testDisplays)
	t.Run("(j) a display's held lower bound", testLowerBounds)
}

// displayedUnknown is a head with active evidence, the captured run known whole, whose pull
// request's record the build before (mainFold) then wrote with an entry in progress and no
// conclusion of a run the series does not know: the claim's bridge takes that display as a held
// queued lower bound with no time, at one version b, its own Seq none, omitted from revisions. It
// answers the rig, the unknown run's observation and b.
func displayedUnknown(t *testing.T) (*guardRig, contracts.CIObservation, uint64) {
	t.Helper()
	g := newGuardRig(t)
	known := capturedEvidenceRun(t)
	observeEvidence(t, g.store, known)
	before := evidenceOf(t, g.store, known)
	unknown := capturedRunAt(t, "in_progress")
	unknown.CheckRunID, unknown.CheckName = known.CheckRunID+1, "unknown"
	g.legacyWrite(t, unknown)
	if rewritten, err := g.store.bridgeBeforeClaim(keyOf(unknown)); err != nil || !rewritten {
		t.Fatalf("the claim's bridge of the unknown run's display answered %t, %v", rewritten, err)
	}
	value := evidenceOf(t, g.store, unknown)
	run := runIn(t, value, unknown)
	b, ok := value.LowerBounds[run.ID]
	if !ok || b != value.Seq || run.Seq != 0 || !run.Held || run.Status != cievidence.RunQueued || run.Conclusion != "" ||
		!run.StartedAt.IsZero() || !run.CompletedAt.IsZero() || value.Ledger.Changes != before.Ledger.Changes+1 || value.hasLiveGuard() {
		t.Fatalf("the unknown run's display imported %+v with bound %d (at %d, held %t), %d changes (was %d); want a held queued lower bound with no time at one version",
			run, b, value.Seq, ok, value.Ledger.Changes, before.Ledger.Changes)
	}
	if records := value.revisionRecord().CheckRuns; len(records) != 1 || records[0].ID != int64(known.CheckRunID) {
		t.Fatalf("a revision carries %+v, want the known run alone", records)
	}
	if check := g.record(t, unknown).Checks[unknown.CheckName]; check.Status != "queued" || check.Conclusion != "" {
		t.Fatalf("the claim's bridge projects the unknown run %+v, want queued", check)
	}
	return g, unknown, b
}

// The rows of ce-v-legacy-unresolved-recovery's (i): a display, an entry in progress with no
// conclusion of any pull request's record, masked or not, is no source observation.
func testDisplays(t *testing.T) {
	for _, status := range []string{"queued", "waiting", "requested", "pending"} {
		t.Run("against a known "+status+" source", func(t *testing.T) {
			g := newGuardRig(t)
			source := capturedRunAt(t, status)
			observeEvidence(t, g.store, source)
			g.answer(t, evidenceHeadOf(source), evidenceOf(t, g.store, source).Seq, source)
			g.discharge(t, source)
			before := evidenceOf(t, g.store, source)
			progress := source
			progress.Status = "in_progress"
			g.legacyWrite(t, progress)
			if rewritten, err := g.store.bridgeBeforeClaim(keyOf(source)); err != nil || !rewritten {
				t.Fatalf("the legacy display was not restored: %t, %v", rewritten, err)
			}
			after := evidenceOf(t, g.store, source)
			if !reflect.DeepEqual(runIn(t, after, source), runIn(t, before, source)) ||
				after.Ledger.Changes != before.Ledger.Changes || after.AskReason != "" {
				t.Fatalf("the display changed the known %s source or committed a version: before %+v, after %+v",
					status, runIn(t, before, source), runIn(t, after, source))
			}
			if check := g.record(t, source).Checks[source.CheckName]; check.Status != status {
				t.Fatalf("the restored display is %+v, want the known %s source", check, status)
			}
			assertEvidenceAsk(t, g.store, source, false)
		})
	}

	t.Run("against a known queued run, over repeated bare answers and two pull requests", func(t *testing.T) {
		g, runs := maskedQueuedHead(t, false)
		low := runs[0]
		head := evidenceHeadOf(low)
		g.answer(t, head, evidenceOf(t, g.store, low).Seq, low)
		g.discharge(t, low)
		progress := low
		progress.Number, progress.Status = "3", "in_progress"
		g.legacyWrite(t, progress)
		mainMarkVerified(t, g.store, keyOf(low))
		g.assertLegacy(t, keyOf(low))
		masked := g.record(t, low)
		if check := masked.Checks[low.CheckName]; check.Status != "in_progress" || check.Conclusion != "" {
			t.Fatalf("the build before's MarkVerified left %+v, want the stale in-progress mask", check)
		}
		known := evidenceOf(t, g.store, low)
		run := runIn(t, known, low)
		if run.Held || run.Status != cievidence.RunQueued || known.hasLiveGuard() {
			t.Fatalf("the qualifying answer left %+v with guards %+v, want the run whole and queued", run, known.Guards)
		}
		for i := range 2 {
			g.answer(t, head, evidenceOf(t, g.store, low).Seq)
			after := evidenceOf(t, g.store, low)
			if !reflect.DeepEqual(runIn(t, after, low), run) || len(after.LowerBounds) != 0 || after.AskReason != "" || after.Ledger.Changes != known.Ledger.Changes+uint64(i+1) {
				t.Fatalf("bare answer %d over two displays left %+v, bounds %+v, asking %q at %d changes; want the run as it was and the answer's version alone",
					i+1, runIn(t, after, low), after.LowerBounds, after.AskReason, after.Ledger.Changes)
			}
		}
		answered := evidenceOf(t, g.store, low)
		for _, key := range []string{keyOf(low), keyOf(progress)} {
			if rewritten, err := g.store.bridgeBeforeClaim(key); err != nil || !rewritten {
				t.Fatalf("the claim's bridge of %s did not restore its display: %t, %v", key, rewritten, err)
			}
			if rewritten, err := g.store.bridgeBeforeClaim(key); err != nil || rewritten {
				t.Fatalf("the claim's bridge of %s wrote it again: %t, %v", key, rewritten, err)
			}
		}
		if after := evidenceOf(t, g.store, low); after.Ledger.Changes != answered.Ledger.Changes || !reflect.DeepEqual(runIn(t, after, low), run) {
			t.Fatalf("restoring two displays committed %d changes (was %d) or moved the run: %+v", after.Ledger.Changes, answered.Ledger.Changes, runIn(t, after, low))
		}
		restored := g.record(t, low)
		if check := restored.Checks[low.CheckName]; check.Status != "queued" || restored.Generation != masked.Generation+1 {
			t.Fatalf("the restoration projects %+v at generation %d, want queued at exactly %d", check, restored.Generation, masked.Generation+1)
		}
		if check := g.record(t, progress).Checks[progress.CheckName]; check.Status != "queued" {
			t.Fatalf("the second pull request's record projects %+v, want queued", check)
		}
		assertEvidenceAsk(t, g.store, low, false)
		g.settleNothing(t, low, "the queued run")
	})

	t.Run("supplies a missing App id to a held known run", func(t *testing.T) {
		g := newGuardRig(t)
		known := capturedEvidenceRun(t)
		observeEvidence(t, g.store, known)
		noApp := capturedRunAt(t, "queued")
		noApp.CheckRunID, noApp.CheckName, noApp.AppID = known.CheckRunID+1, "deploy", ""
		g.legacyWrite(t, noApp)
		if rewritten, err := g.store.bridgeBeforeClaim(keyOf(noApp)); err != nil || !rewritten {
			t.Fatalf("the legacy entry with no App was not bridged: %t, %v", rewritten, err)
		}
		before := evidenceOf(t, g.store, noApp)
		held := runIn(t, before, noApp)
		if !held.Held || held.AppID != 0 {
			t.Fatalf("the legacy entry with no App left %+v, want it held with no App", held)
		}
		displayed := noApp
		displayed.Number, displayed.Status, displayed.AppID = "3", "in_progress", known.AppID
		g.legacyWrite(t, displayed)
		if rewritten, err := g.store.bridgeBeforeClaim(keyOf(displayed)); err != nil || !rewritten {
			t.Fatalf("the display with the App was not bridged: %t, %v", rewritten, err)
		}
		after := evidenceOf(t, g.store, noApp)
		run := runIn(t, after, noApp)
		withApp := held
		withApp.AppID = evidenceNumber(known.AppID)
		if !reflect.DeepEqual(run, withApp) || len(after.LowerBounds) != 0 || after.Ledger.Changes != before.Ledger.Changes+1 {
			t.Fatalf("the display left %+v at %d changes (was %d), want %+v at one version", run, after.Ledger.Changes, before.Ledger.Changes, withApp)
		}
	})

	t.Run("of an unknown run is a held queued lower bound, and again is no change", func(t *testing.T) {
		g, unknown, b := displayedUnknown(t)
		imported := evidenceOf(t, g.store, unknown)
		g.legacyWrite(t, unknown)
		legacy := g.record(t, unknown)
		if rewritten, err := g.store.bridgeBeforeClaim(keyOf(unknown)); err != nil || !rewritten {
			t.Fatalf("the claim's bridge of the display again answered %t, %v; want the record restored", rewritten, err)
		}
		again := evidenceOf(t, g.store, unknown)
		if again.Ledger.Changes != imported.Ledger.Changes || again.LowerBounds[int64(unknown.CheckRunID)] != b || !reflect.DeepEqual(runIn(t, again, unknown), runIn(t, imported, unknown)) {
			t.Fatalf("the display again committed %d changes (was %d) or moved its bound to %d (was %d)", again.Ledger.Changes, imported.Ledger.Changes, again.LowerBounds[int64(unknown.CheckRunID)], b)
		}
		if restored := g.record(t, unknown); restored.Checks[unknown.CheckName].Status != "queued" || restored.Generation != legacy.Generation+1 {
			t.Fatalf("the restoration projects %+v at generation %d, want queued at exactly %d", restored.Checks[unknown.CheckName], restored.Generation, legacy.Generation+1)
		}
		g.settleNothing(t, unknown, "the unknown run's lower bound")
	})
}

// The rows of ce-v-legacy-unresolved-recovery's (j): a display's held lower bound, b, is replaced
// by a read answer whose boundary covers b at any status, confirmed at one version by an observation
// or read of queued or a later status, and left by a read begun before b, or an observation, of a
// status before queued. A projection-only write commits no version, and the build before's genuine
// completion still advances a known run.
func testLowerBounds(t *testing.T) {
	answers := []struct {
		name   string
		answer func(*guardRig, *testing.T, cievidence.Head, uint64, ...contracts.CIObservation)
	}{
		{"RecordAnswer", (*guardRig).answer},
		{"RecordPartialAnswer", (*guardRig).partial},
	}
	for _, status := range []string{"queued", "waiting", "requested", "pending"} {
		for _, answer := range answers {
			t.Run("a covering "+answer.name+" of "+status, func(t *testing.T) {
				g, unknown, b := displayedUnknown(t)
				before := evidenceOf(t, g.store, unknown).Ledger.Changes
				read := unknown
				read.Status = status
				answer.answer(g, t, evidenceHeadOf(unknown), b, read)
				after := evidenceOf(t, g.store, unknown)
				run := runIn(t, after, unknown)
				if _, bound := after.LowerBounds[run.ID]; bound || run.Held || string(run.Status) != status || run.StartedAt != parseEvidenceTime(read.StartedAt) {
					t.Fatalf("the covering %s left %+v (a lower bound %t), want the run %s whole", answer.name, run, bound, status)
				}
				if after.Ledger.Changes != before+1 {
					t.Fatalf("the covering %s committed %d changes after %d, want exactly one", answer.name, after.Ledger.Changes, before)
				}
			})
		}
	}

	t.Run("a covering read of an Option X lower bound ends its guard", func(t *testing.T) {
		g := newGuardRig(t)
		unknown := capturedRunAt(t, "in_progress")
		g.legacyWrite(t, unknown)
		if rewritten, err := g.store.bridgeBeforeClaim(keyOf(unknown)); err != nil || !rewritten {
			t.Fatalf("the bridge of the build before's display answered %t, %v", rewritten, err)
		}
		value := evidenceOf(t, g.store, unknown)
		guard := liveGuard(t, value, unknown)
		b, bound := value.LowerBounds[int64(unknown.CheckRunID)]
		if !bound || b != guard.Seq {
			t.Fatalf("Option X's display left bound %d (held %t) beside guard %+v, want both at the bridge's version", b, bound, guard)
		}
		read := unknown
		read.Status = "waiting"
		g.answer(t, evidenceHeadOf(unknown), b, read)
		after := evidenceOf(t, g.store, unknown)
		if run := runIn(t, after, unknown); after.hasLiveGuard() || len(after.LowerBounds) != 0 || run.Held || run.Status != cievidence.RunWaiting {
			t.Fatalf("the covering read left %+v, guards %+v, bounds %+v; want the run waiting whole and no guard", run, after.Guards, after.LowerBounds)
		}
	})

	t.Run("a read begun before the bound, and an observation, of a status before queued", func(t *testing.T) {
		g, unknown, b := displayedUnknown(t)
		before := evidenceOf(t, g.store, unknown)
		earlier := unknown
		earlier.Status = "waiting"
		g.answer(t, evidenceHeadOf(unknown), b-1, earlier)
		after := evidenceOf(t, g.store, unknown)
		if !reflect.DeepEqual(runIn(t, after, unknown), runIn(t, before, unknown)) || after.LowerBounds[int64(unknown.CheckRunID)] != b {
			t.Fatalf("the read begun before the bound left %+v with bound %d, want the lower bound at %d as it was", runIn(t, after, unknown), after.LowerBounds[int64(unknown.CheckRunID)], b)
		}
		observeEvidence(t, g.store, earlier)
		if observed := evidenceOf(t, g.store, unknown); observed.Ledger.Changes != after.Ledger.Changes || !reflect.DeepEqual(runIn(t, observed, unknown), runIn(t, before, unknown)) {
			t.Fatalf("the waiting observation committed %d changes (was %d) or moved the bound: %+v", observed.Ledger.Changes, after.Ledger.Changes, runIn(t, observed, unknown))
		}
	})

	for _, status := range []string{"queued", "in_progress"} {
		t.Run("an observation of "+status+" confirms the bound at one version", func(t *testing.T) {
			g, unknown, _ := displayedUnknown(t)
			before := evidenceOf(t, g.store, unknown)
			observed := unknown
			observed.Status = status
			observeEvidence(t, g.store, observed)
			after := evidenceOf(t, g.store, unknown)
			run := runIn(t, after, unknown)
			if _, bound := after.LowerBounds[run.ID]; bound || run.Held || string(run.Status) != status || after.Ledger.Changes != before.Ledger.Changes+1 {
				t.Fatalf("the observation left %+v (a lower bound %t) at %d changes (was %d), want it confirmed whole at one version", run, bound, after.Ledger.Changes, before.Ledger.Changes)
			}
			observeEvidence(t, g.store, observed)
			if again := evidenceOf(t, g.store, unknown); again.Ledger.Changes != after.Ledger.Changes {
				t.Fatalf("the duplicate observation committed %d changes (was %d)", again.Ledger.Changes, after.Ledger.Changes)
			}
			mainMarkVerified(t, g.store, keyOf(unknown))
			if rewritten, err := g.store.bridgeBeforeClaim(keyOf(unknown)); err != nil || !rewritten {
				t.Fatalf("the claim's bridge did not restore the build before's record: %t, %v", rewritten, err)
			}
			if projected := evidenceOf(t, g.store, unknown); projected.Ledger.Changes != after.Ledger.Changes {
				t.Fatalf("the projection-only write committed %d changes (was %d)", projected.Ledger.Changes, after.Ledger.Changes)
			}
		})
	}

	t.Run("a legacy completion still advances a known run", func(t *testing.T) {
		g := newGuardRig(t)
		queued := capturedRunAt(t, "queued")
		observeEvidence(t, g.store, queued)
		before := evidenceOf(t, g.store, queued)
		g.legacyWrite(t, capturedRunAt(t, "completed"))
		if rewritten, err := g.store.bridgeBeforeClaim(keyOf(queued)); err != nil || !rewritten {
			t.Fatalf("the legacy completion was not bridged: %t, %v", rewritten, err)
		}
		after := evidenceOf(t, g.store, queued)
		if run := runIn(t, after, queued); run.Status != cievidence.RunCompleted || !run.Held || after.Ledger.Changes != before.Ledger.Changes+1 {
			t.Fatalf("the legacy completion left %+v at %d changes (was %d), want the run completed, held, at one version", run, after.Ledger.Changes, before.Ledger.Changes)
		}
	})
}

// legacyHead is a head whose only record the build before wrote (mainFold), run o completed: the
// store holds no evidence record of it.
func newLegacyGuardHead(t *testing.T) (*guardRig, contracts.CIObservation) {
	t.Helper()
	g := newGuardRig(t)
	o := capturedEvidenceRun(t)
	g.legacyWrite(t, o)
	return g, o
}

// guardedByPass is legacyHead after this build's summary pass, whose bridge makes the head's series
// and guards o's run (Option X), held, with no observation of it: it answers the head's evidence
// record, its read request discharged.
func guardedByPass(t *testing.T) (*guardRig, contracts.CIObservation, evidenceValue) {
	t.Helper()
	g, o := newLegacyGuardHead(t)
	g.settleNothing(t, o, "the pass that guards the build before's run")
	value := evidenceOf(t, g.store, o)
	liveGuard(t, value, o)
	assertActionable(t, value)
	g.discharge(t, o)
	g.assertGuardStats(t, LegacyGuardStats{Heads: 1})
	return g, o, value
}

// The rows of ce-v-legacy-unresolved-recovery's (g): each answer of a read against a live guard,
// and the read request it leaves. Dispatch's delete of the request it listed follows each answer
// (discharge), so a request that stands after it is one the answer renewed; the durable fields the
// gauges read (LegacyGuardAt, LegacyGuardUnreadable) are asserted for each.
func testGuardAnswers(t *testing.T) {
	t.Run("an unreadable answer covering the guard", func(t *testing.T) {
		g, o, value := guardedByPass(t)
		head := evidenceHeadOf(o)
		g.unreadable(t, head, value.Seq)
		after := evidenceOf(t, g.store, o)
		liveGuard(t, after, o)
		if !after.LegacyGuardUnreadable || after.LegacyGuardAt != value.LegacyGuardAt || after.AskReason != "" {
			t.Fatalf("the unreadable answer left unreadable %t, at %d (was %d), asking %q; want the head unreadable, guarded and asking nothing",
				after.LegacyGuardUnreadable, after.LegacyGuardAt, value.LegacyGuardAt, after.AskReason)
		}
		assertEvidenceAsk(t, g.store, o, false)
		g.settleNothing(t, o, "the pass over the unreadable head")
		g.assertGuardStats(t, LegacyGuardStats{UnreadableHeads: 1})

		// A qualifying answer holding the run clears the guard and the unreadable mark, and the next
		// named write settles the run at a generation past the build before's.
		legacy := g.record(t, o)
		g.answer(t, head, after.Seq, o)
		cleared := evidenceOf(t, g.store, o)
		if guard := cleared.Guards[int64(o.CheckRunID)]; guard.live() || guard.Covered != after.Seq || cleared.LegacyGuardUnreadable || cleared.LegacyGuardAt != 0 {
			t.Fatalf("the qualifying answer left guard %+v, unreadable %t, at %d; want it covered at %d and the head unguarded",
				guard, cleared.LegacyGuardUnreadable, cleared.LegacyGuardAt, after.Seq)
		}
		g.assertGuardStats(t, LegacyGuardStats{})
		observeEvidence(t, g.store, o)
		settled := onlySettlement(t, g.settle(t, o), "the named write after the qualifying answer")
		if run := runOf(t, settled, o.CheckName); run.ID != o.CheckRunID || run.Conclusion != "success" || settled.Generation <= legacy.Generation {
			t.Fatalf("the settlement %+v is not run %d past the build before's generation %d", settled, o.CheckRunID, legacy.Generation)
		}
	})

	t.Run("a series-creating unreadable answer", func(t *testing.T) {
		g, o := newLegacyGuardHead(t)
		head := evidenceHeadOf(o)
		g.unreadable(t, head, 0)
		value := evidenceOf(t, g.store, o)
		guard := liveGuard(t, value, o)
		if guard.Seq != value.Seq || value.LegacyGuardUnreadable {
			t.Fatalf("the series-creating answer guarded at %d, unreadable %t; want the guard at its own %d, actionable", guard.Seq, value.LegacyGuardUnreadable, value.Seq)
		}
		assertActionable(t, value)
		g.assertGuardStats(t, LegacyGuardStats{Heads: 1})
		assertEvidenceAsk(t, g.store, o, true)
		g.assertSeeded(t, 1, o, value.Series, guardByLegacyRecord)
		listed := listedAsk(t, g.writer, head)
		g.unreadable(t, head, value.Seq)
		after := evidenceOf(t, g.store, o)
		liveGuard(t, after, o)
		if !after.LegacyGuardUnreadable || after.AskReason != "" {
			t.Fatalf("the unreadable answer covering the guard left unreadable %t asking %q", after.LegacyGuardUnreadable, after.AskReason)
		}
		doneAsking(t, g.writer, head, listed)
		assertEvidenceAsk(t, g.store, o, false)
		g.assertGuardStats(t, LegacyGuardStats{UnreadableHeads: 1})
	})

	for _, answer := range []struct {
		name   string
		answer func(*guardRig, *testing.T, cievidence.Head, uint64, ...contracts.CIObservation)
		unread string
	}{
		{"RecordAnswer", (*guardRig).answer, ""},
		{"RecordPartialAnswer", (*guardRig).partial, partialCause},
	} {
		t.Run("a low-boundary "+answer.name, func(t *testing.T) {
			g, o, value := guardedByPass(t)
			guard := liveGuard(t, value, o)
			answer.answer(g, t, evidenceHeadOf(o), guard.Seq-1, o)
			after := evidenceOf(t, g.store, o)
			if again := liveGuard(t, after, o); again != guard || after.Unreadable != answer.unread {
				t.Fatalf("the low-boundary answer left guard %+v (was %+v) and unreadable %q, want the guard as it was and %q", again, guard, after.Unreadable, answer.unread)
			}
			if runIn(t, after, o).Held {
				t.Fatal("the answer left the run it returned held, so the guard would not be what keeps the head asking")
			}
			assertEvidenceAsk(t, g.store, o, true)
			assertActionable(t, after)
			g.assertGuardStats(t, LegacyGuardStats{Heads: 1})
		})

		t.Run("a series-creating "+answer.name, func(t *testing.T) {
			g, o := newLegacyGuardHead(t)
			answer.answer(g, t, evidenceHeadOf(o), 0, o)
			value := evidenceOf(t, g.store, o)
			if guard := liveGuard(t, value, o); guard.Seq != value.Seq || runIn(t, value, o).Held {
				t.Fatalf("the series-creating answer guarded at %d and left the run %+v, want the guard at its own %d and the run whole", guard.Seq, runIn(t, value, o), value.Seq)
			}
			assertEvidenceAsk(t, g.store, o, true)
			assertActionable(t, value)
			g.assertGuardStats(t, LegacyGuardStats{Heads: 1})
			g.assertSeeded(t, 1, o, value.Series, guardByLegacyRecord)
		})

		t.Run("a qualifying "+answer.name+" holding the run", func(t *testing.T) {
			g, o, value := guardedByPass(t)
			answer.answer(g, t, evidenceHeadOf(o), value.Seq, o)
			after := evidenceOf(t, g.store, o)
			if guard := after.Guards[int64(o.CheckRunID)]; guard.live() || guard.Covered != value.Seq || after.LegacyGuardAt != 0 || after.LegacyGuardUnreadable {
				t.Fatalf("the qualifying answer left guard %+v at %d, want it covered at %d and the head unguarded", guard, after.LegacyGuardAt, value.Seq)
			}
			g.assertGuardStats(t, LegacyGuardStats{})
			legacy := g.record(t, o)
			observeEvidence(t, g.store, o)
			settled := onlySettlement(t, g.settle(t, o), "the named write after the qualifying answer")
			if settled.Generation <= legacy.Generation || runOf(t, settled, o.CheckName).Conclusion != "success" {
				t.Fatalf("the settlement %+v is not past the build before's generation %d", settled, legacy.Generation)
			}
		})
	}

	t.Run("a qualifying answer that omits the guarded run", func(t *testing.T) {
		g, o := newLegacyGuardHead(t)
		head := evidenceHeadOf(o)
		g.answer(t, head, 0, o)
		value := evidenceOf(t, g.store, o)
		g.discharge(t, o)
		listed, _ := askedAt(t, g.store, head)
		g.answer(t, head, value.Seq)
		after := evidenceOf(t, g.store, o)
		if guard := liveGuard(t, after, o); guard.Seq != value.Seq || after.AskReason != askGuarded {
			t.Fatalf("the answer omitting the run left guard %+v asking %q, want the guard live and the head owing a read for it", guard, after.AskReason)
		}
		assertActionable(t, after)
		g.assertGuardStats(t, LegacyGuardStats{Heads: 1})
		if revision, asked := askedAt(t, g.store, head); asked || revision != listed {
			t.Fatalf("the answer omitting the run left a request at %d (asked %t), want none past the delete at %d", revision, asked, listed)
		}
		assertEvidenceAsk(t, g.store, o, false)
		// The head's next source write renews the request.
		if _, err := g.writer.RecordStatus(t.Context(), capturedStatus(t, "175d7a859059de58dca3d18822fd5e9d42adcdbf", o)); err != nil {
			t.Fatal(err)
		}
		assertEvidenceAsk(t, g.store, o, true)
	})
}

// A completed entry of a pull request's record whose run the evidence record holds unresolved after
// a read begun before the run's stale completion answers it is never claimed or published: the
// read's failure settles nothing the record took after its boundary, the record still passes the
// stale success, and the publish gate writes it again from the evidence record, with no evidence
// version, projecting the run in progress (the ci-fold model's
// thePublishGateHoldsALowBoundaryReadConflictTest).
func TestThePublishGateHoldsALowBoundaryReadConflict(t *testing.T) {
	g := newGuardRig(t)
	failed, late := failedAndLate(t)
	head := evidenceHeadOf(failed)
	boundary := boundaryOf(t, g.writer, head)
	observeEvidence(t, g.store, late)
	if check := g.record(t, late).Checks[late.CheckName]; check.Status != "completed" || check.Conclusion != "success" {
		t.Fatalf("the stale success is projected %+v", check)
	}
	g.answer(t, head, boundary, failed)
	before := evidenceOf(t, g.store, failed)
	if !runIn(t, before, failed).Unresolved {
		t.Fatalf("the read begun before the stale success settled it: %+v", runIn(t, before, failed))
	}
	if check := g.record(t, late).Checks[late.CheckName]; check.Status != "completed" || check.Conclusion != "success" || !before.accountsFor(g.record(t, late)) {
		t.Fatalf("the record no longer passes the stale success the evidence accounts for: %+v", check)
	}
	g.settleNothing(t, late, "the pass over the stale success")
	if after := evidenceOf(t, g.store, failed); after.Seq != before.Seq {
		t.Fatalf("the gate committed evidence %d over %d, want none", after.Seq, before.Seq)
	}
	g.assertMasked(t, failed, failed.CheckName, failed.CheckRunID)
}

// A marker that a bare read answer leaves in a pull request's record within its series is inert:
// the read settled the run (RecordAnswer, RecordPartialAnswer) or left it unresolved
// (RecordUnreadable), which is the series' proof of it, so neither the claim's bridge nor a source
// write seeds a guard of it, commits a version or asks a read. Where the read settled the run, the
// claim's bridge restores the projection from live evidence with the read's failure and no marker,
// once; where it left the run unresolved, the projection is already the evidence's and the bridge
// writes nothing. An explicit named write then settles the read's failure (the ci-fold model's
// aStaleMarkerAfterABareAnswerIsInertTest).
func TestAStaleMarkerIsInertWithinItsSeries(t *testing.T) {
	for _, row := range []struct {
		name    string
		answer  func(*testing.T, *guardRig, cievidence.Head, uint64, contracts.CIObservation)
		settles bool
	}{
		{"RecordAnswer", func(t *testing.T, g *guardRig, head cievidence.Head, boundary uint64, o contracts.CIObservation) {
			g.answer(t, head, boundary, o)
		}, true},
		{"RecordPartialAnswer", func(t *testing.T, g *guardRig, head cievidence.Head, boundary uint64, o contracts.CIObservation) {
			g.partial(t, head, boundary, o)
		}, true},
		{"RecordUnreadable", func(t *testing.T, g *guardRig, head cievidence.Head, boundary uint64, _ contracts.CIObservation) {
			g.unreadable(t, head, boundary)
		}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			g := newGuardRig(t)
			failed, late := failedAndLate(t)
			first := g.unresolvedAfterPublishedFailure(t, failed, late)
			head := evidenceHeadOf(failed)
			listed := listedAsk(t, g.writer, head)
			row.answer(t, g, head, boundaryOf(t, g.writer, head), failed)
			doneAsking(t, g.writer, head, listed)
			assertEvidenceAsk(t, g.store, failed, false)
			answered := evidenceOf(t, g.store, failed)
			run := runIn(t, answered, failed)
			_, equalRead := answered.EqualReads[run.ID]
			if !run.Unresolved && run.Read == nil && !equalRead || len(answered.Guards) != 0 {
				t.Fatalf("the answer left run %d with no unresolved/read proof, or guarded: %+v", failed.CheckRunID, answered)
			}
			g.assertMasked(t, failed, failed.CheckName, failed.CheckRunID)
			if bridged, err := g.store.bridgeBeforeClaim(keyOf(failed)); err != nil || bridged != row.settles {
				t.Fatalf("the claim's bridge of the stale marker answered %t, %v; want a restoring write exactly where the read settled the run (%t)", bridged, err, row.settles)
			}
			if bridged, err := g.store.bridgeBeforeClaim(keyOf(failed)); err != nil || bridged {
				t.Fatalf("the claim's bridge after the restoration answered %t, %v; want no write", bridged, err)
			}
			observeEvidence(t, g.store, failed)
			after := evidenceOf(t, g.store, failed)
			if after.Seq != answered.Seq || len(after.Guards) != 0 || after.LegacyGuardAt != answered.LegacyGuardAt {
				t.Fatalf("the stale marker committed %d over %d, guarded %+v or moved LegacyGuardAt from %d to %d", after.Seq, answered.Seq, after.Guards, answered.LegacyGuardAt, after.LegacyGuardAt)
			}
			assertEvidenceAsk(t, g.store, failed, false)
			g.assertSeeded(t, 0, failed, "", "")
			if !row.settles {
				g.assertMasked(t, failed, failed.CheckName, failed.CheckRunID)
				g.settleNothing(t, failed, "the run the unreadable answer left unresolved")
				return
			}
			st := g.record(t, failed)
			if check := st.Checks[failed.CheckName]; check.Status != "completed" || check.Conclusion != "failure" || markerOf(st) != nil {
				t.Fatalf("the named write projected %+v with marker %v, want the read's failure and no marker", check, markerOf(st))
			}
			settled := onlySettlement(t, g.settle(t, failed), "the named write after the bare answer")
			if run := runOf(t, settled, failed.CheckName); run.Conclusion != "failure" || settled.Generation <= first.Generation {
				t.Fatalf("the settlement %+v is not the read's failure past generation %d", settled, first.Generation)
			}
		})
	}
}

// A marker that survives its head's evidence re-stamps its guard at the first version of the series
// made again, above the boundary of a read begun before the expiry: that read's answer, which holds
// the run, leaves the guard live and the run unresolved, and no settlement passes it (the ci-fold
// model's aLowBoundaryReadLeavesTheGuardTest).
func TestAMarkerRestampsItsGuardAboveAReadBegunBeforeTheExpiry(t *testing.T) {
	for _, path := range expiryPaths {
		t.Run(path.name, func(t *testing.T) {
			g := newGuardRig(t)
			failed, late := failedAndLate(t)
			g.unresolvedAfterPublishedFailure(t, failed, late)
			head := evidenceHeadOf(failed)
			prior := g.record(t, failed).Ext.EvidenceSeq
			boundary := boundaryOf(t, g.writer, head)
			g.expire(t, path, failed)
			observeEvidence(t, g.store, late)
			value := evidenceOf(t, g.store, failed)
			guard := liveGuard(t, value, failed)
			g.answer(t, head, boundary, failed)
			after := evidenceOf(t, g.store, failed)
			if again := liveGuard(t, after, failed); again != guard || !runIn(t, after, failed).Unresolved {
				t.Fatalf("the read begun before the expiry left guard %+v (was %+v) and the run %+v, want both as they were", again, guard, runIn(t, after, failed))
			}
			if guard.Seq != value.LowestSeq || guard.Seq <= prior || guard.Seq <= boundary {
				t.Fatalf("the marker re-stamped at %d, want the new series' first version %d, above the record's evidence %d and the read's boundary %d",
					guard.Seq, value.LowestSeq, prior, boundary)
			}
			assertActionable(t, after)
			g.settleNothing(t, failed, "the pass after the old read's answer")
		})
	}
}

// Only a read answer that holds a guarded run, with a boundary at or above the guard's version,
// clears it: a partial answer holding it clears it although the record stays not complete, and a
// named write then settles the read's failure; an unreadable answer and an answer of a lower
// boundary leave it (the ci-fold model's aPartialAnswerHoldingTheRunClearsTheGuardTest,
// anUnreadableAnswerLeavesTheGuardTest and aLowBoundaryReadLeavesTheGuardTest).
func TestOnlyAReadAnswerHoldingTheRunAtItsGuardClearsIt(t *testing.T) {
	guarded := func(t *testing.T) (*guardRig, contracts.CIObservation, evidenceValue) {
		g := newGuardRig(t)
		failed, late := failedAndLate(t)
		g.unresolvedAfterPublishedFailure(t, failed, late)
		g.expire(t, expiryPaths[1], failed)
		observeEvidence(t, g.store, late)
		value := evidenceOf(t, g.store, failed)
		liveGuard(t, value, failed)
		return g, failed, value
	}
	t.Run("a partial answer holding the run", func(t *testing.T) {
		g, failed, value := guarded(t)
		g.partial(t, evidenceHeadOf(failed), value.Seq, failed)
		after := evidenceOf(t, g.store, failed)
		run := runIn(t, after, failed)
		if guard := after.Guards[int64(failed.CheckRunID)]; guard.live() || guard.Covered != value.Seq || after.Complete || run.Unresolved || run.Conclusion != cievidence.ConclusionFailure {
			t.Fatalf("the partial answer left guard %+v, complete %t and the run %+v; want the guard covered at %d, the record not complete and the failure taken",
				guard, after.Complete, run, value.Seq)
		}
		observeEvidence(t, g.store, failed)
		settled := onlySettlement(t, g.settle(t, failed), "the named write after the partial answer")
		if runOf(t, settled, failed.CheckName).Conclusion != "failure" {
			t.Fatalf("the settlement after the partial answer is %+v, want the failure", settled)
		}
	})
	t.Run("an unreadable answer", func(t *testing.T) {
		g, failed, value := guarded(t)
		g.unreadable(t, evidenceHeadOf(failed), value.Seq)
		after := evidenceOf(t, g.store, failed)
		if guard := liveGuard(t, after, failed); guard != value.Guards[int64(failed.CheckRunID)] || !after.LegacyGuardUnreadable {
			t.Fatalf("the unreadable answer left guard %+v (was %+v), unreadable %t", guard, value.Guards, after.LegacyGuardUnreadable)
		}
		g.settleNothing(t, failed, "the pass after the unreadable answer")
	})
	t.Run("an answer of a lower boundary", func(t *testing.T) {
		g, failed, value := guarded(t)
		guard := liveGuard(t, value, failed)
		g.answer(t, evidenceHeadOf(failed), guard.Seq-1, failed)
		after := evidenceOf(t, g.store, failed)
		if again := liveGuard(t, after, failed); again != guard {
			t.Fatalf("the low-boundary answer left guard %+v, want %+v", again, guard)
		}
		assertActionable(t, after)
		g.settleNothing(t, failed, "the pass after the low-boundary answer")
	})
}

// The marker (RecordExt.UnresolvedRuns) holds the sorted check-run ids of the runs the record
// projects that the evidence record holds unresolved or guarded, and nothing else: no conclusion,
// name or time, and no run of a lower id than its name's run that the record does not project. Two
// stores given the same observations in either order write the same marker, and an equal redelivery
// leaves it and the record as they are. A change of the marker alone is a write that re-arms
// nothing (diffExt), the snapshot (Hash) leaves it out, and the build before's State decodes a
// record holding it, dropping Ext alone.
func TestTheMarkerHoldsOnlyTheProjectedUnresolvedIDs(t *testing.T) {
	failed, late := failedAndLate(t)
	var records [2]State
	for i, order := range [][]contracts.CIObservation{{failed, late}, {late, failed}} {
		g := newGuardRig(t)
		for _, o := range order {
			observeEvidence(t, g.store, o)
		}
		records[i] = g.record(t, failed)
		raw, wire, revision := storedRaw(t, g.store, keyOf(failed))
		var ext map[string]json.RawMessage
		if err := json.Unmarshal(wire["ext"], &ext); err != nil {
			t.Fatal(err)
		}
		if want := "[" + strconv.FormatUint(failed.CheckRunID, 10) + "]"; string(ext["unresolved_runs"]) != want {
			t.Fatalf("the record's ext holds unresolved_runs %s, want %s alone", ext["unresolved_runs"], want)
		}
		for _, o := range order {
			observeEvidence(t, g.store, o)
		}
		if again, _, after := storedRaw(t, g.store, keyOf(failed)); after != revision || string(again) != string(raw) {
			t.Fatalf("an equal redelivery wrote the record again (revision %d to %d)", revision, after)
		}

		decoded := reflect.New(mainStateType())
		if err := json.Unmarshal(raw, decoded.Interface()); err != nil {
			t.Fatalf("the build before's State does not decode a record holding the marker: %v", err)
		}
		again, err := json.Marshal(decoded.Interface())
		if err != nil {
			t.Fatal(err)
		}
		delete(wire, "ext")
		withoutExt, err := json.Marshal(wire)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(decodeWire(t, again), decodeWire(t, withoutExt)) {
			t.Fatalf("the build before's State lost more than Ext of a record holding the marker:\n%s\n%s", raw, again)
		}
	}
	if !slices.Equal(records[0].Ext.UnresolvedRuns, records[1].Ext.UnresolvedRuns) || records[0].Hash() != records[1].Hash() {
		t.Fatalf("the two orders wrote markers %v and %v, snapshots %s and %s", records[0].Ext.UnresolvedRuns, records[1].Ext.UnresolvedRuns, records[0].Hash(), records[1].Hash())
	}

	st := records[0]
	unmarked := st
	ext := *st.Ext
	ext.UnresolvedRuns = nil
	unmarked.Ext = &ext
	if unmarked.Hash() != st.Hash() {
		t.Fatal("the marker moves the snapshot")
	}
	if rearms, writes := diffExt(&ext, *st.Ext); rearms || !writes {
		t.Fatalf("a change of the marker alone re-arms %t and writes %t, want a write that re-arms nothing", rearms, writes)
	}

	t.Run("a run of a lower id than its name's run", func(t *testing.T) {
		g := newGuardRig(t)
		rerun := failed
		rerun.CheckRunID++
		rerun.Conclusion = "success"
		observeEvidence(t, g.store, failed)
		observeEvidence(t, g.store, late)
		observeEvidence(t, g.store, rerun)
		if !runIn(t, evidenceOf(t, g.store, failed), failed).Unresolved {
			t.Fatal("the rerun left the first run resolved")
		}
		st := g.record(t, failed)
		if markerOf(st) != nil || st.Checks[failed.CheckName].CheckRunID != checkRunID(rerun.CheckRunID) || st.Checks[failed.CheckName].Conclusion != "success" {
			t.Fatalf("the record projects %+v with marker %v, want the rerun's pass and no marker of the run it does not project", st.Checks, markerOf(st))
		}
	})
}

// The marker and the guards stay within the bounds the store already holds each record to. A pull
// request's record holding the marker is refused before commit where the marker would take it past
// maxRecordBytes, as any record is (sealRecord), and the marker costs at most an id and a comma for
// each run the record projects. A head's evidence record at the record bound with a guard of every
// run, each at its largest, is stored within maxRecordBytes and maxEvidenceValueBytes, run output
// giving way first, with each guard read back; a run's guard record is one entry of the map, and
// the series' own fields with LegacyGuardAt and LegacyGuardUnreadable at their largest beside the
// longest reason a head asks a read for (askGuarded) stay within maxSourceMetadataBytes
// (TestEveryEvidenceValueStaysWithinItsSizedBound).
func TestTheMarkerAndTheGuardsStayWithinTheRecordBounds(t *testing.T) {
	t.Run("the marker in a pull request's record", func(t *testing.T) {
		st := State{Owner: "acme", Repo: "widgets", Number: "7", SHA: strings.Repeat("a", 40), Checks: map[string]Check{}, Ext: &RecordExt{EvidenceSeq: math.MaxUint64}}
		var marker []checkRunID
		for i := range 64 {
			id := checkRunID(math.MaxUint64 - uint64(i))
			st.Checks[fmt.Sprintf("check-%02d", i)] = Check{Name: fmt.Sprintf("check-%02d", i), CheckRunID: id, URL: "https://github.com/acme/widgets/runs/" + strconv.FormatUint(uint64(id), 10), Status: "in_progress", ObservedAt: "2026-12-01T09:55:00Z"}
			marker = append(marker, id)
		}
		slices.Sort(marker)
		unmarked, err := encodeRecord(&st)
		if err != nil {
			t.Fatal(err)
		}
		st.Ext.UnresolvedRuns = marker
		marked, err := encodeRecord(&st)
		if err != nil {
			t.Fatal(err)
		}
		cost := len(marked) - len(unmarked)
		if limit := len(marker)*(20+1) + len(`,"unresolved_runs":[]`); cost > limit {
			t.Fatalf("the marker of %d runs costs %d bytes, above an id and a comma each (%d)", len(marker), cost, limit)
		}
		// Pad one entry so the record fits its bound without the marker and passes it with it.
		padded := st.Checks["check-00"]
		padded.URL += strings.Repeat("u", maxRecordBytes-len(unmarked)-cost/2)
		st.Checks["check-00"] = padded
		st.Ext.UnresolvedRuns = nil
		if _, err := sealRecord("key", &st, false, "", 0); err != nil {
			t.Fatalf("the record without its marker is refused: %v", err)
		}
		st.Ext.UnresolvedRuns = marker
		if _, err := sealRecord("key", &st, false, "", 0); !errors.Is(err, bus.ErrTooLarge) {
			t.Fatalf("the record whose marker takes it past %d bytes answered %v, want its bound's refusal", maxRecordBytes, err)
		}
	})

	t.Run("the guards of an evidence record at its bound", func(t *testing.T) {
		s, _, _ := evidenceRig(t)
		o := capturedEvidenceRun(t)
		random := rand.New(rand.NewPCG(8376, 5))
		value := evidenceValue{Kind: evidenceKind, Series: "0123456789abcdefghijklmnopqrstuv", Seq: math.MaxUint64, LowestSeq: math.MaxUint64,
			Record: cievidence.Record{Head: evidenceHeadOf(o)}, Guards: map[int64]runGuard{}, UnresolvedAt: map[int64]int64{},
			LegacyGuardAt: math.MaxInt64, LegacyGuardUnreadable: true, AskReason: askGuarded,
			FirstSeq: math.MaxUint64, BridgedAt: math.MaxUint64, WholeReadAt: math.MaxUint64, HoldAt: math.MaxInt64}
		for i := range 300 {
			run := evidenceRun(o)
			run.ID += int64(i)
			run.Output = cievidence.CutOutput("", randomText(random, cievidence.OutputRunes))
			run.Unresolved, run.Seq = true, math.MaxUint64
			value.Record.CheckRuns = append(value.Record.CheckRuns, run)
			value.Guards[run.ID] = runGuard{Seq: math.MaxUint64, Covered: math.MaxUint64, At: math.MaxInt64, Why: guardByLateRecord}
			value.UnresolvedAt[run.ID] = math.MaxInt64
		}
		fillCarriedConflicts(&value)
		data, err := s.encodeEvidence(&value)
		if err != nil {
			t.Fatalf("the evidence record at its bound with a guard of every run was refused: %v", err)
		}
		frame, err := sourceParts(data)
		if err != nil {
			t.Fatal(err)
		}
		if len(frame.record) > maxRecordBytes || len(data)+headWriteHeaderBytes(value.Record.Head) > maxEvidenceValueBytes {
			t.Fatalf("the record is %d bytes compressed and the value %d stored, above %d and %d", len(frame.record), len(data), maxRecordBytes, maxEvidenceValueBytes)
		}
		read, _, _, err := decodeHeadSource(value.Record.Head, leaderMessage{Subject: evidenceSubject(value.Record.Head, sourceKeyPrefix+value.Series), Data: data})
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(read.Guards, value.Guards) || !reflect.DeepEqual(read.UnresolvedAt, value.UnresolvedAt) || len(read.Guards) != len(read.Record.CheckRuns) ||
			read.LegacyGuardAt != value.LegacyGuardAt || !read.LegacyGuardUnreadable || read.HoldAt != value.HoldAt {
			t.Fatalf("the stored value read back %d guards and %d unresolved starts of %d runs, at %d unreadable %t", len(read.Guards), len(read.UnresolvedAt), len(read.Record.CheckRuns), read.LegacyGuardAt, read.LegacyGuardUnreadable)
		}
		if len(value.CarriedConflicts) != 2*len(value.Record.CheckRuns) || !reflect.DeepEqual(read.CarriedConflicts, value.CarriedConflicts) {
			t.Fatalf("the stored value read back %d of %d kept carried conclusions", len(read.CarriedConflicts), len(value.CarriedConflicts))
		}
		t.Logf("compressed: the record of %d guarded runs %d bytes, the stored value %d", len(value.Record.CheckRuns), len(frame.record), len(data))
	})

	t.Run("a guard is seeded only for a run the record holds", func(t *testing.T) {
		value := evidenceValue{Record: cievidence.Record{CheckRuns: []cievidence.CheckRun{{ID: 1, Status: cievidence.RunCompleted}}}}
		if value.seedGuard(2, 5, guardByMarker, 5) || !value.seedGuard(1, 5, guardByMarker, 5) || value.seedGuard(1, 6, guardByMarker, 6) || len(value.Guards) != 1 {
			t.Fatalf("the guards are %+v, want one of run 1 at 5", value.Guards)
		}
	})
}

// The change that begins a head's episode of live guards, its LegacyGuardAt moved from 0, logs one
// line, ci legacy guard seeded, naming the head, why the guard was seeded and the series; the
// changes of the same episode log none, a seed of another run among them; and the episode that
// begins after a read cleared the last guard logs its own.
func TestAGuardEpisodeIsLoggedOnce(t *testing.T) {
	g := newGuardRig(t)
	failed, late := failedAndLate(t)
	g.unresolvedAfterPublishedFailure(t, failed, late)
	g.assertSeeded(t, 0, failed, "", "")
	g.expire(t, expiryPaths[1], failed)
	observeEvidence(t, g.store, late)
	value := evidenceOf(t, g.store, failed)
	g.assertSeeded(t, 1, failed, value.Series, guardByMarker)

	// Equal redelivery, a second PR projection and a summary pass stay in the same episode.
	second := late
	second.Number = "3"
	observeEvidence(t, g.store, second)
	observeEvidence(t, g.store, late)
	g.settle(t, late)
	if again := evidenceOf(t, g.store, failed); again.LegacyGuardAt != value.LegacyGuardAt {
		t.Fatalf("the episode's start moved from %d to %d", value.LegacyGuardAt, again.LegacyGuardAt)
	}
	g.assertSeeded(t, 1, failed, value.Series, guardByMarker)

	head := evidenceHeadOf(failed)
	g.answer(t, head, boundaryOf(t, g.writer, head), failed)
	if cleared := evidenceOf(t, g.store, failed); cleared.LegacyGuardAt != 0 || cleared.hasLiveGuard() {
		t.Fatalf("the read left the episode at %d with guards %+v", cleared.LegacyGuardAt, cleared.Guards)
	}
	g.expire(t, expiryPaths[1], failed)
	observeEvidence(t, g.store, late)
	next := evidenceOf(t, g.store, failed)
	if next.LegacyGuardAt == 0 {
		t.Fatal("the marker after the second expiry began no episode")
	}
	g.assertSeeded(t, 2, failed, next.Series, guardByMarker)
}
