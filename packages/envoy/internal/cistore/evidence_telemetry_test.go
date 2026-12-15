package cistore

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
)

// unresolve makes the run o names unresolved in g's series: its failure, then its success, two
// completions that differ. It answers the failure, the run's true state.
func (g *guardRig) unresolve(t *testing.T, o contracts.CIObservation) contracts.CIObservation {
	t.Helper()
	failed := o
	failed.Status, failed.Conclusion = "completed", "failure"
	observeEvidence(t, g.store, failed)
	stale := failed
	stale.Conclusion = "success"
	observeEvidence(t, g.store, stale)
	if !runIn(t, evidenceOf(t, g.store, failed), failed).Unresolved {
		t.Fatalf("run %d's two completions left it resolved", failed.CheckRunID)
	}
	return failed
}

// settleRun is a read at the head's current version of o's head that returns runs, which settles
// each one the series holds unresolved.
func (g *guardRig) settleRun(t *testing.T, o contracts.CIObservation, runs ...contracts.CIObservation) {
	t.Helper()
	g.answer(t, evidenceHeadOf(o), evidenceOf(t, g.store, o).Seq, runs...)
}

// unreadableLines is each "ci legacy guard unreadable" line the rig logged.
func (g *guardRig) unreadableLines() []map[string]any {
	return loggedLines(g.logs, "ci legacy guard unreadable")
}

// since is the start a seeded line dates, as the line writes it.
func since(at time.Time) string {
	return at.UTC().Format(time.RFC3339Nano)
}

// assertDated fails t unless value's head is waiting on a standing constraint begun at at, its
// series logged lines seeded lines naming that start last, the last for reason.
func (g *guardRig) assertDated(t *testing.T, value evidenceValue, at time.Time, lines int, reason string) {
	t.Helper()
	got := g.seededIn(value.Series)
	if value.LegacyGuardAt != at.UnixNano() || len(got) != lines {
		t.Fatalf("LegacyGuardAt is %d with %d seeded lines (%v), want %d with %d", value.LegacyGuardAt, len(got), got, at.UnixNano(), lines)
	}
	if last := got[len(got)-1]; last["reason"] != reason || last["since"] != since(at) {
		t.Fatalf("the latest seeded line is %v, want reason %q since %s", last, reason, since(at))
	}
}

// testUnresolvedTelemetry is row (g): a head waiting on an unresolved run has the telemetry of a
// guarded one, and LegacyGuardAt dates its earliest standing constraint.
func testUnresolvedTelemetry(t *testing.T) {
	t.Run("one: an unresolved middle run holds the skipped primary, counted once until its read", func(t *testing.T) {
		g := newGuardRig(t)
		r := newHoldRuns(t)
		observeEvidence(t, g.store, r.passed)
		began := g.fake.Now()
		g.unresolve(t, r.failed)
		observeEvidence(t, g.store, r.skipped)
		g.assertHeld(t, r.skipped, "a skipped primary over an unresolved middle run")
		g.assertDated(t, evidenceOf(t, g.store, r.skipped), began, 1, heldUnresolved)
		g.fake.Advance(30 * time.Second)
		g.assertGuardStats(t, LegacyGuardStats{Heads: 1, OldestAgeSeconds: 30})
		g.settleRun(t, r.skipped, r.read()...)
		if value := evidenceOf(t, g.store, r.skipped); value.LegacyGuardAt != 0 || len(value.UnresolvedAt) != 0 {
			t.Fatalf("the releasing read left LegacyGuardAt %d and unresolved starts %v", value.LegacyGuardAt, value.UnresolvedAt)
		}
		g.assertGuardStats(t, LegacyGuardStats{})
		observeEvidence(t, g.store, r.skipped)
		settled := onlySettlement(t, g.settle(t, r.skipped), "the skipped primary after its read")
		if !slices.Equal(settled.ConcludedRuns, failedConcluded) {
			t.Fatalf("the settlement names %+v, want %+v", settled.ConcludedRuns, failedConcluded)
		}
	})

	t.Run("two: an unreadable answer covering the unresolving version", func(t *testing.T) {
		g := newGuardRig(t)
		r := newHoldRuns(t)
		g.unresolve(t, r.failed)
		head := evidenceHeadOf(r.failed)
		version := runIn(t, evidenceOf(t, g.store, r.failed), r.failed).Seq
		g.unreadable(t, head, version-1)
		if value := evidenceOf(t, g.store, r.failed); value.LegacyGuardUnreadable || len(g.unreadableLines()) != 0 {
			t.Fatalf("an unreadable answer below the unresolving version marked the head %t, logging %v", value.LegacyGuardUnreadable, g.unreadableLines())
		}
		g.assertGuardStats(t, LegacyGuardStats{Heads: 1})
		g.unreadable(t, head, evidenceOf(t, g.store, r.failed).Seq)
		value := evidenceOf(t, g.store, r.failed)
		if lines := g.unreadableLines(); !value.LegacyGuardUnreadable || len(lines) != 1 || lines[0]["state"] != "set" || lines[0]["series"] != value.Series {
			t.Fatalf("the covering unreadable answer left the mark %t, logging %v; want one set line", value.LegacyGuardUnreadable, lines)
		}
		g.assertGuardStats(t, LegacyGuardStats{UnreadableHeads: 1})
	})

	t.Run("three: constraints that begin while one stands move nothing", func(t *testing.T) {
		g := newGuardRig(t)
		r := newHoldRuns(t)
		docs := holdRun(t, 600, "docs", "queued", "", "7")
		observeEvidence(t, g.store, docs)
		g.expire(t, expiryPaths[0], docs)
		observeEvidence(t, g.store, r.passed)
		if value := evidenceOf(t, g.store, r.passed); value.BridgedAt == 0 || value.HoldAt != 0 {
			t.Fatalf("the series anchored %d and held at %d, want the anchor and no hold yet", value.BridgedAt, value.HoldAt)
		}
		began := g.fake.Now()
		g.unresolve(t, r.failed)
		g.fake.Advance(time.Minute)
		g.unresolve(t, holdRun(t, 410, "test", "completed", "failure", "7"))
		g.fake.Advance(time.Minute)
		held := g.fake.Now()
		observeEvidence(t, g.store, holdRun(t, 600, "docs", "completed", "skipped", "7"))
		value := evidenceOf(t, g.store, r.passed)
		if value.HoldAt != held.UnixNano() {
			t.Fatalf("the hold began at %d, want %d", value.HoldAt, held.UnixNano())
		}
		g.assertDated(t, value, began, 1, heldUnresolved)
	})

	t.Run("four: a settled record re-arms once as a run becomes unresolved", func(t *testing.T) {
		g := newGuardRig(t)
		r := newHoldRuns(t)
		observeEvidence(t, g.store, r.failed)
		published := onlySettlement(t, g.settle(t, r.failed), "the failure")
		stale := r.failed
		stale.Conclusion = "success"
		for range 2 {
			observeEvidence(t, g.store, stale)
			if st := g.record(t, r.failed); st.Generation != published.Generation+1 {
				t.Fatalf("the unresolved run moved the record to %d, want exactly %d", st.Generation, published.Generation+1)
			}
		}
		g.settleRun(t, r.failed, r.failed)
		observeEvidence(t, g.store, r.failed)
		settled := onlySettlement(t, g.settle(t, r.failed), "the named write after the covering read")
		if settled.Generation != published.Generation+2 || !slices.Equal(settled.Failed.Checks, []string{"lint"}) {
			t.Fatalf("the settlement is %+v, want lint failed at exactly %d", settled, published.Generation+2)
		}
	})

	t.Run("five: overlapping constraints that each release within the bound", func(t *testing.T) {
		const bound = 10 * time.Minute
		g := newGuardRig(t)
		start := g.fake.Now()
		minute := func(m int) {
			t.Helper()
			g.fake.Advance(start.Add(time.Duration(m) * time.Minute).Sub(g.fake.Now()))
		}
		a := holdRun(t, 100, "a", "completed", "failure", "7")
		b := holdRun(t, 200, "b", "completed", "failure", "7")
		c := holdRun(t, 300, "c", "completed", "failure", "7")
		other := holdRun(t, 100, "a", "completed", "failure", "8")
		other.SHA = "89abcdef0123456789abcdef0123456789abcdef"
		g.unresolve(t, a)
		g.unresolve(t, other)
		scrape := func(m int, heads, age int64) {
			t.Helper()
			minute(m)
			g.assertGuardStats(t, LegacyGuardStats{Heads: heads, OldestAgeSeconds: age})
			if time.Duration(age)*time.Second > 9*time.Minute || m >= int(bound/time.Minute) && time.Duration(age)*time.Second >= bound {
				t.Fatalf("at minute %d the oldest age is %ds, past the drain bound's reading", m, age)
			}
		}
		scrape(4, 2, 4*60)
		minute(5)
		g.settleRun(t, other, other)
		scrape(6, 1, 6*60)
		minute(8)
		g.unresolve(t, b)
		scrape(8, 1, 8*60)
		minute(9)
		g.settleRun(t, a, a)
		g.assertDated(t, evidenceOf(t, g.store, a), start.Add(8*time.Minute), 2, heldUnresolved)
		scrape(10, 1, 2*60)
		minute(16)
		g.unresolve(t, c)
		minute(17)
		g.settleRun(t, b, b)
		g.assertDated(t, evidenceOf(t, g.store, b), start.Add(16*time.Minute), 3, heldUnresolved)
		scrape(17, 1, 60)
		minute(25)
		g.settleRun(t, c, c)
		if value := evidenceOf(t, g.store, c); value.LegacyGuardAt != 0 {
			t.Fatalf("the last release left LegacyGuardAt %d", value.LegacyGuardAt)
		}
		scrape(26, 0, 0)
		if lines := g.seededLines(); len(lines) != 4 {
			t.Fatalf("the heads logged %d seeded lines, want two episodes' and two moves': %v", len(lines), lines)
		}
	})

	t.Run("six: a constraint that never releases while newer ones come and go", func(t *testing.T) {
		const bound = 10 * time.Minute
		g := newGuardRig(t)
		start := g.fake.Now()
		minute := func(m int) {
			t.Helper()
			g.fake.Advance(start.Add(time.Duration(m) * time.Minute).Sub(g.fake.Now()))
		}
		a := holdRun(t, 100, "a", "completed", "failure", "7")
		g.unresolve(t, a)
		for i, m := range []int{2, 6} {
			newer := holdRun(t, uint64(200+i), "b", "completed", "failure", "7")
			minute(m)
			g.unresolve(t, newer)
			minute(m + 2)
			g.settleRun(t, newer, newer)
		}
		minute(10)
		g.assertDated(t, evidenceOf(t, g.store, a), start, 1, heldUnresolved)
		g.assertGuardStats(t, LegacyGuardStats{Heads: 1, OldestAgeSeconds: int64(bound / time.Second)})
	})
}

// testHoldTelemetry is row (h): a held head's gauges and unreadable lines, and the line that ends
// its series.
func testHoldTelemetry(t *testing.T) {
	t.Run("the gauges while held and the unreadable mark's set and clear", func(t *testing.T) {
		g := newGuardRig(t)
		r := newHoldRuns(t)
		_, s1 := g.heldAfterExpiry(t, expiryPaths[0], r)
		head := evidenceHeadOf(r.skipped)
		g.fake.Advance(time.Minute)
		g.assertGuardStats(t, LegacyGuardStats{Heads: 1, OldestAgeSeconds: 60})
		g.unreadable(t, head, evidenceOf(t, g.store, r.skipped).Seq)
		g.assertGuardStats(t, LegacyGuardStats{UnreadableHeads: 1})
		g.answer(t, head, s1, r.read()...)
		value := evidenceOf(t, g.store, r.skipped)
		lines := g.unreadableLines()
		if value.LegacyGuardUnreadable || len(lines) != 2 || lines[0]["state"] != "set" || lines[1]["state"] != "clear" || lines[1]["series"] != value.Series {
			t.Fatalf("the releasing answer left the mark %t, logging %v; want one set and one clear line", value.LegacyGuardUnreadable, lines)
		}
		g.assertGuardStats(t, LegacyGuardStats{})
		g.answer(t, head, evidenceOf(t, g.store, r.skipped).Seq, r.read()...)
		if again := g.unreadableLines(); len(again) != 2 {
			t.Fatalf("a repeat answer logged %v", again[2:])
		}
	})

	for _, end := range []struct {
		name string
		line string
		end  func(t *testing.T, g *guardRig, head cievidence.Head)
	}{
		{"a receipt", "ci revision expired", expiryPaths[0].expire},
		{"a backstop removal with no receipt", "ci revision expiry outcome missing", func(t *testing.T, g *guardRig, head cievidence.Head) {
			t.Helper()
			expiryPaths[1].expire(t, g, head)
			// The series' deadline is on the stream leader's clock, so the sweep looks past it there.
			g.loop.sweepDue(testwait.Context(t), time.Now().Add(EvidenceBucketConfig().TTL))
		}},
	} {
		t.Run("a flagged head's series ends by "+end.name, func(t *testing.T) {
			g := newGuardRig(t)
			r := newHoldRuns(t)
			g.heldAfterExpiry(t, expiryPaths[0], r)
			head := evidenceHeadOf(r.skipped)
			g.unreadable(t, head, evidenceOf(t, g.store, r.skipped).Seq)
			series := evidenceOf(t, g.store, r.skipped).Series
			g.assertGuardStats(t, LegacyGuardStats{UnreadableHeads: 1})
			end.end(t, g, head)
			g.assertGuardStats(t, LegacyGuardStats{})
			ends := testwait.Until(t, "the series' end line", func() ([]map[string]any, bool) {
				var ends []map[string]any
				for _, line := range loggedLines(g.logs, end.line) {
					if line["series"] == series {
						ends = append(ends, line)
					}
				}
				return ends, len(ends) > 0
			})
			if len(ends) != 1 || ends[0]["sha"] != head.SHA || ends[0]["expired_at"] == nil {
				t.Fatalf("the flagged head's series logged %v, want one %q line with its expiry time", ends, end.line)
			}
		})
	}
}

// testOverlappingWrites is row (l): each write that changes a record's projected snapshot moves its
// generation by exactly one, a run's unresolved interval and another check's arrival included, and
// a reclaim of a claim that stood through them moves it once more.
func testOverlappingWrites(t *testing.T) {
	r := newHoldRuns(t)
	x := holdRun(t, 500, "build", "completed", "success", "7")
	stale := r.failed
	stale.Conclusion = "success"

	t.Run("a published record", func(t *testing.T) {
		g := newGuardRig(t)
		observeEvidence(t, g.store, r.failed)
		published := onlySettlement(t, g.settle(t, r.failed), "the failure")
		observeEvidence(t, g.store, stale)
		observeEvidence(t, g.store, x)
		if st := g.record(t, x); st.Generation != published.Generation+2 {
			t.Fatalf("the unresolved run and check build left the record at %d, want exactly %d", st.Generation, published.Generation+2)
		}
		g.settleRun(t, x, r.failed, x)
		observeEvidence(t, g.store, x)
		settled := onlySettlement(t, g.settle(t, x), "the named write after the covering read")
		if settled.Generation != published.Generation+3 || !slices.Equal(settled.Failed.Checks, []string{"lint"}) {
			t.Fatalf("the settlement is %+v, want lint failed at exactly %d", settled, published.Generation+3)
		}
	})

	t.Run("a claim that stands through them", func(t *testing.T) {
		g := newGuardRig(t)
		verifying := g.verifyingStore(t)
		z := testSummarizer(verifying, 0)
		pub := &recPub{}
		key := keyOf(r.failed)
		observeEvidence(t, g.store, r.failed)
		if published := settleVerifyingPass(t, g, verifying, z, pub, key); len(published) != 0 {
			t.Fatalf("the verifying pass published %+v before an answer", published)
		}
		claimed := g.record(t, r.failed)
		if claimed.Claim == nil || claimed.Claim.Generation != claimed.Generation {
			t.Fatalf("the verifying pass left the claim %+v at generation %d", claimed.Claim, claimed.Generation)
		}
		observeEvidence(t, g.store, stale)
		observeEvidence(t, g.store, x)
		if published := settleVerifyingPass(t, g, verifying, z, pub, key); len(published) != 0 {
			t.Fatalf("the pass over the record not ready published %+v", published)
		}
		if st := g.record(t, x); st.Generation != claimed.Generation+2 || st.Claim == nil || st.Claim.Generation != claimed.Generation {
			t.Fatalf("the record not ready is at %d with claim %+v, want %d under the claim of %d", st.Generation, st.Claim, claimed.Generation+2, claimed.Generation)
		}
		g.settleRun(t, x, r.failed, x)
		observeEvidence(t, g.store, x)
		for _, pass := range []string{"the reclaiming pass", "the claim at the reclaimed generation"} {
			if published := settleVerifyingPass(t, g, verifying, z, pub, key); len(published) != 0 {
				t.Fatalf("%s published %+v", pass, published)
			}
		}
		if st := g.record(t, x); st.Generation != claimed.Generation+4 || st.Claim == nil || st.Claim.Generation != claimed.Generation+4 {
			t.Fatalf("the reclaim left the record at %d with claim %+v, want both at exactly %d", st.Generation, st.Claim, claimed.Generation+4)
		}
		head := contracts.CIHead{Owner: x.Owner, Repo: x.Repo, Number: x.Number, SHA: x.SHA}
		if _, err := g.writer.MarkVerified(t.Context(), head, requestOf(t, z, key), streamOf(t, g.writer)); err != nil {
			t.Fatal(err)
		}
		settled := onlySettlement(t, settleVerifyingPass(t, g, verifying, z, pub, key), "the reclaimed failure")
		if settled.Generation != claimed.Generation+4 || !slices.Equal(settled.Failed.Checks, []string{"lint"}) {
			t.Fatalf("the settlement is %+v, want lint failed at exactly %d", settled, claimed.Generation+4)
		}
	})
}
