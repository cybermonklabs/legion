package cistore

import (
	"fmt"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
)

// holdRun is a check run of name in concludedObservation's capture shape, App 57789 on
// mainBuildHead, whose observation names pull request number.
func holdRun(t *testing.T, id uint64, name, status, conclusion, number string) contracts.CIObservation {
	t.Helper()
	completed := ""
	if status == "completed" {
		completed = "2026-12-01T09:56:00Z"
	}
	o := mainBuildRun(t, "check_run", fmt.Sprintf(`{"id": %d, "name": %q, "head_sha": %q,
		"status": %q, "conclusion": %q, "started_at": "2026-12-01T09:51:00Z", "completed_at": %q,
		"html_url": "https://github.com/acme/widgets/runs/%d", "check_suite": {"id": 9001}, "app": {"id": 57789, "slug": "other-app"}}`,
		id, name, mainBuildHead.sha, status, conclusion, completed, id))
	o.Number = number
	return o
}

// holdRuns is the schedule of the whole-read hold's rows: run 100 of lint succeeds, run 200 fails
// and then reports success, so the series holds it unresolved, and primary 300 is queued, then
// completes skipped.
type holdRuns struct {
	passed, failed, flipped, queued, skipped contracts.CIObservation
}

func newHoldRuns(t *testing.T) holdRuns {
	t.Helper()
	r := holdRuns{
		passed:  concludedObservation(t, 100, "completed", "success"),
		failed:  concludedObservation(t, 200, "completed", "failure"),
		queued:  concludedObservation(t, 300, "queued", ""),
		skipped: concludedObservation(t, 300, "completed", "skipped"),
	}
	r.flipped = r.failed
	r.flipped.Conclusion = "success"
	return r
}

// read is what a read of GitHub returns of the schedule's runs once all completed: 100 success, 200
// failure, and 300 skipped.
func (r holdRuns) read() []contracts.CIObservation {
	return []contracts.CIObservation{r.passed, r.failed, r.skipped}
}

// failedConcluded is the concluded run main's fold names of the schedule's settled record: run 200's
// failure, above run 100's success.
var failedConcluded = []ConcludedRunRef{{Name: "lint", ID: 200, Conclusion: "failure", Group: "failed"}}

// beforeExpiry folds the schedule's runs up to queued primary 300 into this build's series, so
// pull request 7's record shows 300 queued and holds no marker (run 200 is not projected), and
// answers that record's generation.
func (g *guardRig) beforeExpiry(t *testing.T, r holdRuns) uint64 {
	t.Helper()
	for _, o := range []contracts.CIObservation{r.passed, r.failed, r.flipped, r.queued} {
		observeEvidence(t, g.store, o)
	}
	if !runIn(t, evidenceOf(t, g.store, r.failed), r.failed).Unresolved {
		t.Fatal("run 200's two completions left it resolved")
	}
	st := g.record(t, r.queued)
	if check := st.Checks["lint"]; check.CheckRunID != 300 || check.Status != "queued" || markerOf(st) != nil {
		t.Fatalf("the record before the expiry is %+v, want lint at queued run 300 and no marker", st)
	}
	return st.Generation
}

// heldAfterExpiry is row (a)'s schedule: the runs before the expiry, the expiry by path, and then
// primary 300's skipped completion, which starts the series that bridges pull request 7's record.
// It answers the record's generation before the expiry and the series' first version, S1.
func (g *guardRig) heldAfterExpiry(t *testing.T, path expiryPath, r holdRuns) (uint64, uint64) {
	t.Helper()
	before := g.beforeExpiry(t, r)
	g.expire(t, path, r.queued)
	observeEvidence(t, g.store, r.skipped)
	return before, evidenceOf(t, g.store, r.skipped).Seq
}

// assertHeld fails t unless pull request o names' record projects lint in progress with no
// conclusion and names no concluded run, after a named write of this build, and this build's pass
// publishes nothing of it.
func (g *guardRig) assertHeld(t *testing.T, o contracts.CIObservation, what string) {
	t.Helper()
	observeEvidence(t, g.store, o)
	st := g.record(t, o)
	if check := st.Checks["lint"]; check.Status != "in_progress" || check.Conclusion != "" || settlementReady(st) || SummaryOf(st).ConcludedRuns != nil {
		t.Fatalf("%s: lint is %+v (ready %t), want it held in progress with no conclusion", what, check, settlementReady(st))
	}
	g.settleNothing(t, o, what)
}

// assertReleased fails t unless the named write of o after a releasing read settles lint skipped at
// generation, naming concluded.
func (g *guardRig) assertReleased(t *testing.T, o contracts.CIObservation, generation uint64, concluded []ConcludedRunRef, what string) {
	t.Helper()
	observeEvidence(t, g.store, o)
	st := g.record(t, o)
	if check := st.Checks["lint"]; check.Status != "completed" || check.Conclusion != "skipped" || st.Generation != generation {
		t.Fatalf("%s: lint is %+v at generation %d, want it completed skipped at %d", what, check, st.Generation, generation)
	}
	settled := onlySettlement(t, g.settle(t, o), what)
	if settled.Generation != generation || !slices.Equal(settled.ConcludedRuns, concluded) {
		t.Fatalf("%s: the settlement is at generation %d naming %+v, want %d naming %+v", what, settled.Generation, settled.ConcludedRuns, generation, concluded)
	}
}

// seededIn is each line of a constraint episode's start the rig logged of series.
func (g *guardRig) seededIn(series string) []map[string]any {
	var lines []map[string]any
	for _, line := range g.seededLines() {
		if line["series"] == series {
			lines = append(lines, line)
		}
	}
	return lines
}

// lateRecord saves the record o names as the bucket holds it and purges it, so no record of that
// pull request is left; restore writes those bytes back with a conditional write, as a writer of an
// earlier series that wrote late, and waits until the rig's copy holds them.
func (g *guardRig) lateRecord(t *testing.T, o contracts.CIObservation) (restore func()) {
	t.Helper()
	raw, _, _ := storedRaw(t, g.store, keyOf(o))
	kv := g.store.watcher.KV().WatchHandle()
	if err := kv.Purge(testnats.Context(t), keyOf(o)); err != nil {
		t.Fatal(err)
	}
	return func() {
		t.Helper()
		var revision uint64
		var err error
		if entry, getErr := kv.Get(testnats.Context(t), keyOf(o)); getErr == nil {
			revision, err = kv.Update(testnats.Context(t), keyOf(o), raw, entry.Revision())
		} else {
			revision, err = kv.Create(testnats.Context(t), keyOf(o), raw)
		}
		if err != nil {
			t.Fatal(err)
		}
		cachedAt(t, g.store, keyOf(o), revision)
	}
}

// A completed skipped primary of a series that bridged a pull request's record predating it waits
// for the series' whole read: that record, written in an earlier series or dropped of its lower
// runs, cannot show that no lower run of the name failed. The rows of ce-v-unresolved-recovery's
// whole-read hold:
//
//	(a) primary 300, queued at the last write, completes skipped after the expiry, by the sweep's
//	    receipt and by the purge: held, re-armed once, guarded in the gauges and asking a read;
//	(b) answers below S1, and an unreadable answer, leave it held and asking; an unreadable answer
//	    covering S1 moves the head to the unreadable count, and one below a later guard does not;
//	(c) a second expiry before any whole read: the second series' own S1 holds 300, the early read
//	    releases nothing, and the release names the run that failed in the first recreated series;
//	(d) a whole answer at or above S1, and a partial one, release it at the next generation;
//	(e) after that release a skipped completion of another name settles at once;
//	(f) a series that bridged no record predating it settles a skipped primary at once;
//	(i) a record of the expired series written late anchors the hold once, as one uncertainty
//	    transition that owes its revision, also where it carries only a display of a known run; and
//	    a record a writer of the build before rewrites or makes before this build bridges it is
//	    guarded by Option X (testLateLegacyRecords).
func TestASkippedPrimaryWaitsForAWholeReadAfterABridge(t *testing.T) {
	for _, path := range expiryPaths {
		t.Run("(a) late completion after "+path.name, func(t *testing.T) {
			g := newGuardRig(t)
			r := newHoldRuns(t)
			before, _ := g.heldAfterExpiry(t, path, r)
			value := evidenceOf(t, g.store, r.skipped)
			st := g.record(t, r.skipped)
			if check := st.Checks["lint"]; check.CheckRunID != 300 || check.Status != "in_progress" || check.Conclusion != "" ||
				settlementReady(st) || SummaryOf(st).ConcludedRuns != nil || st.Generation != before+1 {
				t.Fatalf("the skipped completion left lint %+v (ready %t) at generation %d, want 300 in progress at %d",
					check, settlementReady(st), st.Generation, before+1)
			}
			g.settleNothing(t, r.skipped, "a skipped primary after a bridge")
			if value.LegacyGuardAt != g.fake.Now().UnixNano() {
				t.Fatalf("the hold's episode began at %d, want the rig's %d", value.LegacyGuardAt, g.fake.Now().UnixNano())
			}
			assertEvidenceAsk(t, g.store, r.skipped, true)
			if lines := g.seededIn(value.Series); len(lines) != 1 || lines[0]["reason"] != heldByWholeRead {
				t.Fatalf("the series logged %v, want one seeded line for the whole-read hold", lines)
			}
			g.assertGuardStats(t, LegacyGuardStats{Heads: 1})
		})
	}

	t.Run("(b) answers that leave it held", func(t *testing.T) {
		g := newGuardRig(t)
		r := newHoldRuns(t)
		_, s1 := g.heldAfterExpiry(t, expiryPaths[0], r)
		head := evidenceHeadOf(r.skipped)
		for _, below := range []struct {
			name   string
			answer func(*guardRig, *testing.T, cievidence.Head, uint64, ...contracts.CIObservation)
		}{{"a whole answer", (*guardRig).answer}, {"a partial answer", (*guardRig).partial}} {
			g.discharge(t, r.skipped)
			below.answer(g, t, head, s1-1, r.read()...)
			value := evidenceOf(t, g.store, r.skipped)
			if value.AskReason != askWholeRead || value.LegacyGuardUnreadable {
				t.Fatalf("%s below S1 left the head asking %q, unreadable %t; want the hold asking", below.name, value.AskReason, value.LegacyGuardUnreadable)
			}
			assertEvidenceAsk(t, g.store, r.skipped, true)
			g.assertHeld(t, r.skipped, below.name+" below S1")
			g.assertGuardStats(t, LegacyGuardStats{Heads: 1})
		}
		g.discharge(t, r.skipped)
		g.unreadable(t, head, s1-1)
		if value := evidenceOf(t, g.store, r.skipped); value.LegacyGuardUnreadable {
			t.Fatal("an unreadable answer below S1 marked the head unreadable")
		}
		assertEvidenceAsk(t, g.store, r.skipped, true)
		g.assertHeld(t, r.skipped, "an unreadable answer below S1")
		g.assertGuardStats(t, LegacyGuardStats{Heads: 1})

		g.unreadable(t, head, evidenceOf(t, g.store, r.skipped).Seq)
		if value := evidenceOf(t, g.store, r.skipped); !value.LegacyGuardUnreadable || value.LegacyGuardAt == 0 {
			t.Fatalf("an unreadable answer covering S1 left unreadable %t at %d, want the head unreadable and held", value.LegacyGuardUnreadable, value.LegacyGuardAt)
		}
		g.assertHeld(t, r.skipped, "an unreadable answer covering S1")
		g.assertGuardStats(t, LegacyGuardStats{UnreadableHeads: 1})
	})

	t.Run("(b) an unreadable answer below a guard seeded after S1", func(t *testing.T) {
		g := newGuardRig(t)
		r := newHoldRuns(t)
		before := g.beforeExpiry(t, r)
		marked := holdRun(t, 410, "test", "completed", "failure", "8")
		observeEvidence(t, g.store, marked)
		flipped := marked
		flipped.Conclusion = "success"
		observeEvidence(t, g.store, flipped)
		if got := markerOf(g.record(t, marked)); !slices.Equal(got, []uint64{410}) {
			t.Fatalf("pull request 8's record marks %v, want run 410", got)
		}
		restore := g.lateRecord(t, marked)
		g.expire(t, expiryPaths[0], r.queued)
		observeEvidence(t, g.store, r.skipped)
		s1 := evidenceOf(t, g.store, r.skipped).Seq
		if st := g.record(t, r.skipped); st.Generation != before+1 {
			t.Fatalf("the hold moved the record to %d, want %d", st.Generation, before+1)
		}
		restore()
		observeEvidence(t, g.store, r.skipped)
		value := evidenceOf(t, g.store, r.skipped)
		guard := liveGuard(t, value, marked)
		if guard.Seq <= s1 {
			t.Fatalf("the late record's marker seeded its guard at %d, want above S1 %d", guard.Seq, s1)
		}
		g.discharge(t, r.skipped)
		g.unreadable(t, evidenceHeadOf(r.skipped), s1)
		if value := evidenceOf(t, g.store, r.skipped); value.LegacyGuardUnreadable {
			t.Fatal("an unreadable answer below the guard's version marked the head unreadable")
		}
		assertEvidenceAsk(t, g.store, r.skipped, true)
		g.assertGuardStats(t, LegacyGuardStats{Heads: 1})
	})

	t.Run("(c) a second expiry before any whole read", func(t *testing.T) {
		g := newGuardRig(t)
		r := newHoldRuns(t)
		path := expiryPaths[0]
		g.heldAfterExpiry(t, path, r)
		early := evidenceOf(t, g.store, r.skipped).Seq
		between := concludedObservation(t, 250, "completed", "success")
		observeEvidence(t, g.store, between)
		between.Conclusion = "failure"
		observeEvidence(t, g.store, between)
		if !runIn(t, evidenceOf(t, g.store, between), between).Unresolved {
			t.Fatal("run 250's two completions left it resolved")
		}
		st := g.record(t, between)
		if check := st.Checks["lint"]; check.Status != "in_progress" || markerOf(st) != nil {
			t.Fatalf("the record before the second expiry is %+v, want lint held and no marker", st)
		}
		generation := st.Generation
		g.expire(t, path, between)
		observeEvidence(t, g.store, r.skipped)
		second := evidenceOf(t, g.store, r.skipped)
		if second.Seq <= early {
			t.Fatalf("the second series began at %d, want above the early read's boundary %d", second.Seq, early)
		}
		if st := g.record(t, r.skipped); st.Generation != generation {
			t.Fatalf("the second series moved the record to %d with no change of its snapshot, want %d", st.Generation, generation)
		}
		g.assertHeld(t, r.skipped, "the second series' skipped primary")
		held := g.record(t, r.skipped)
		g.answer(t, evidenceHeadOf(r.skipped), early, r.read()...)
		g.assertHeld(t, r.skipped, "an answer of a read begun in the first recreated series")
		// The early answer releases nothing, but its run 200 failure is the highest readable run below
		// 300 that concludes, so the held entry's concluded run changes and the record moves by one.
		answered := g.record(t, r.skipped)
		if concluded := answered.Checks["lint"].Concluded; concluded.CheckRunID != 200 || concluded.Conclusion != "failure" || answered.Generation != held.Generation+1 {
			t.Fatalf("the early answer left the held entry carrying %+v at generation %d, want run 200's failure at %d", concluded, answered.Generation, held.Generation+1)
		}
		g.answer(t, evidenceHeadOf(r.skipped), evidenceOf(t, g.store, r.skipped).Seq, r.passed, r.failed, between, r.skipped)
		g.assertReleased(t, r.skipped, held.Generation+2, []ConcludedRunRef{{Name: "lint", ID: 250, Conclusion: "failure", Group: "failed"}}, "the release after a second expiry")
	})

	for _, release := range []struct {
		name   string
		answer func(*guardRig, *testing.T, cievidence.Head, uint64, ...contracts.CIObservation)
	}{{"a whole answer", (*guardRig).answer}, {"a partial answer", (*guardRig).partial}} {
		t.Run("(d) and (e) "+release.name+" at S1 releases it", func(t *testing.T) {
			g := newGuardRig(t)
			r := newHoldRuns(t)
			before, s1 := g.heldAfterExpiry(t, expiryPaths[0], r)
			release.answer(g, t, evidenceHeadOf(r.skipped), s1, r.read()...)
			if value := evidenceOf(t, g.store, r.skipped); value.LegacyGuardAt != 0 || value.AskReason == askWholeRead {
				t.Fatalf("the releasing answer left the head at %d asking %q", value.LegacyGuardAt, value.AskReason)
			}
			g.assertGuardStats(t, LegacyGuardStats{})
			g.assertReleased(t, r.skipped, before+2, failedConcluded, "the named write after the releasing read")

			docs := holdRun(t, 600, "docs", "completed", "skipped", "7")
			observeEvidence(t, g.store, docs)
			st := g.record(t, docs)
			if check := st.Checks["docs"]; check.Status != "completed" || check.Conclusion != "skipped" || !settlementReady(st) {
				t.Fatalf("another name's skipped completion after the release is %+v, want it settled at once", check)
			}
			onlySettlement(t, g.settle(t, docs), "another name's skipped completion after the release")
		})
	}

	t.Run("(f) a series that bridged no record predating it", func(t *testing.T) {
		g := newGuardRig(t)
		r := newHoldRuns(t)
		for _, o := range []contracts.CIObservation{r.passed, r.failed, r.skipped} {
			observeEvidence(t, g.store, o)
		}
		settled := onlySettlement(t, g.settle(t, r.skipped), "a skipped primary of a fresh series")
		if !slices.Equal(settled.ConcludedRuns, failedConcluded) {
			t.Fatalf("the fresh series settled naming %+v, want %+v", settled.ConcludedRuns, failedConcluded)
		}
		if value := evidenceOf(t, g.store, r.skipped); value.LegacyGuardAt != 0 || len(g.seededLines()) != 0 {
			t.Fatalf("a fresh series held at %d, logging %v", value.LegacyGuardAt, g.seededLines())
		}
	})

	for _, variant := range []struct {
		name  string
		first func(holdRuns) contracts.CIObservation
	}{
		{"a late record of the expired series", func(r holdRuns) contracts.CIObservation { return r.passed }},
		{"a late record carrying only a display of a known run", func(r holdRuns) contracts.CIObservation { return r.skipped }},
	} {
		t.Run("(i) "+variant.name, func(t *testing.T) {
			g := newGuardRig(t)
			r := newHoldRuns(t)
			for _, o := range []contracts.CIObservation{r.passed, r.failed, r.flipped, r.skipped} {
				observeEvidence(t, g.store, o)
			}
			late := g.record(t, r.skipped)
			if check := late.Checks["lint"]; check.CheckRunID != 300 || check.Status != "in_progress" {
				t.Fatalf("the live series projects lint %+v, want 300 held by unresolved run 200", check)
			}
			restore := g.lateRecord(t, r.skipped)
			g.expire(t, expiryPaths[0], r.skipped)
			first := variant.first(r)
			observeEvidence(t, g.store, first)
			created := evidenceOf(t, g.store, first)
			s1 := created.Seq
			if created.BridgedAt != 0 {
				t.Fatalf("a series whose first change bridged no record anchored the hold at %d", created.BridgedAt)
			}
			restore()
			if derivedExt(g.record(t, first).Ext).EvidenceSeq >= s1 {
				t.Fatal("the late record is not one of the expired series")
			}
			observeEvidence(t, g.store, first)
			anchored := evidenceOf(t, g.store, first)
			if anchored.BridgedAt != s1 || anchored.Ledger.Changes != created.Ledger.Changes+1 || !owesSeq(anchored, anchored.Seq) {
				t.Fatalf("the late record's bridge anchored %d at %d, %d changes (was %d), owing %+v; want S1 %d in one change that owes its revision",
					anchored.BridgedAt, anchored.Seq, anchored.Ledger.Changes, created.Ledger.Changes, anchored.Ledger.Owed, s1)
			}
			observeEvidence(t, g.store, first)
			if again := evidenceOf(t, g.store, first); again.Seq != anchored.Seq {
				t.Fatalf("bridging the established anchor again committed %d", again.Seq)
			}
			if st := g.record(t, first); derivedExt(st.Ext).EvidenceSeq < s1 {
				t.Fatal("this build's write did not rewrite the late record at the current evidence")
			}
			g.discharge(t, r.skipped)
			g.answer(t, evidenceHeadOf(r.skipped), s1-1, r.passed)
			assertEvidenceAsk(t, g.store, r.skipped, true)
			g.assertHeld(t, r.skipped, "a redelivered completion after the late record")
			g.answer(t, evidenceHeadOf(r.skipped), evidenceOf(t, g.store, r.skipped).Seq, r.read()...)
			observeEvidence(t, g.store, r.skipped)
			settled := onlySettlement(t, g.settle(t, r.skipped), "the release after the late record")
			if !slices.Equal(settled.ConcludedRuns, failedConcluded) {
				t.Fatalf("the late record's head settled naming %+v, want %+v", settled.ConcludedRuns, failedConcluded)
			}
		})
	}
	t.Run("(i) late records of the build before", testLateLegacyRecords)
	t.Run("(h) the hold's telemetry", testHoldTelemetry)
}

// owesSeq reports whether value's ledger owes a revision carrying the change seq: its change owes
// or joins one (R4).
func owesSeq(value evidenceValue, seq uint64) bool {
	return slices.ContainsFunc(value.Ledger.Owed, func(r owedRange) bool { return r.LowestSeq <= seq && seq <= r.Seq })
}

// testAHiddenRunBelowAConcludingRun is row (j) of TestAHiddenLowerRunHoldsASkippedCheck: in a live
// series, run 100 unresolved below run 200's failure decides nothing, so primary 300 settles skipped
// at once naming 200, as main's fold does.
func testAHiddenRunBelowAConcludingRun(t *testing.T) {
	g := newGuardRig(t)
	unresolved := concludedObservation(t, 100, "completed", "success")
	observeEvidence(t, g.store, unresolved)
	unresolved.Conclusion = "failure"
	observeEvidence(t, g.store, unresolved)
	if !runIn(t, evidenceOf(t, g.store, unresolved), unresolved).Unresolved {
		t.Fatal("run 100's two completions left it resolved")
	}
	r := newHoldRuns(t)
	observeEvidence(t, g.store, r.failed)
	observeEvidence(t, g.store, r.skipped)
	settled := onlySettlement(t, g.settle(t, r.skipped), "a skipped primary above a concluding run")
	if run := runOf(t, settled, "lint"); run.ID != 300 || run.Conclusion != "skipped" || !slices.Equal(settled.ConcludedRuns, failedConcluded) {
		t.Fatalf("the settlement names lint %+v and %+v, want 300 skipped naming %+v", run, settled.ConcludedRuns, failedConcluded)
	}
}
