//go:build unix

package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
)

// These tests restore the fake replicas' tables from a backup, with the writer stopped and under
// a running writer, and check that the canaries of the marks find every restore that removed rows
// a mark claims: setup then starts below them, so every message is in events.bus or inside a gap
// row again.

// srStepLimit bounds the steps a test drives while it waits for the writer to get somewhere.
const srStepLimit = 40

// gapOver reports whether a gap row of the stream's key on the replica covers first through last.
func gapOver(r *rig, first, last uint64) bool {
	return slices.ContainsFunc(r.gapsOn(r.a), func(g fakeGap) bool { return g.First <= first && last <= g.Last })
}

// srMarkedAt reports whether the writer's p and its newest mark are at through.
func srMarkedAt(d *driver, through uint64) func() bool {
	return func() bool {
		v := d.view()
		return !d.setupDue && v.p == through && v.newest != nil && v.newest.through == through
	}
}

// srCatchUp steps at least twice, so a restore is found by a round and the setup after it, then
// until p is at the stream's last sequence with no gap held, and reports whether it got there.
func srCatchUp(d *driver) bool {
	for i := range srStepLimit {
		_ = d.step()
		v := d.view()
		if i > 0 && !d.setupDue && v.ready && v.p >= d.r.last() && len(v.gaps) == 0 {
			return true
		}
	}
	return false
}

// srMustCatchUp is srCatchUp for a writer the case expects to catch up; a writer that does not is
// reported and the case's assertions still run.
func srMustCatchUp(d *driver) {
	d.r.t.Helper()
	if !srCatchUp(d) {
		v := d.view()
		d.r.t.Errorf("the writer did not catch up in %d steps: p %d, last %d, gaps held %v, errors %v", srStepLimit, v.p, d.r.last(), v.gaps, d.errs)
	}
}

// A ClickHouse restore while the writer is stopped, in each order its tables can come back in:
// the marks from an earlier backup than the rows (the backup's own order), the marks from a later
// one, events.bus alone, events.gaps alone, and the rows restored with the marks left as they
// were. Every message is stored again or inside a gap again: the cold start takes the highest mark
// whose canaries are all present, so it reads the restored-away rows again and writes the expiry
// gap again.
func TestAStoreRestoreWhileTheWriterIsStoppedLacksNothingInEachTableOrder(t *testing.T) {
	t.Parallel()
	for _, order := range []struct {
		name    string
		restore func(c *fakeCluster, early, late fakeBackup)
	}{
		{"marks first", func(c *fakeCluster, early, late fakeBackup) {
			c.restore(early, fakeMarks)
			c.restore(late, fakeBus, fakeItems, fakeGaps)
		}},
		{"marks last", func(c *fakeCluster, early, late fakeBackup) {
			c.restore(early, fakeBus, fakeItems, fakeGaps)
			c.restore(late, fakeMarks)
		}},
		{"bus only", func(c *fakeCluster, early, _ fakeBackup) { c.restore(early, fakeBus, fakeItems) }},
		{"gaps only", func(c *fakeCluster, early, _ fakeBackup) { c.restore(early, fakeGaps) }},
		{"marks unrestored", func(c *fakeCluster, early, _ fakeBackup) { c.restore(early, fakeBus, fakeItems, fakeGaps) }},
	} {
		t.Run(order.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, "table-order", "only")
			first := r.driver(rigTiming(), r.a)
			r.publish(names("a", 1, 3)...)
			first.stepUntil("a-1..3 marked", srStepLimit, srMarkedAt(first, 3))
			early := r.a.backup()
			r.publish(names("b", 1, 4)...)
			first.stepUntil("b-1..4 marked", srStepLimit, srMarkedAt(first, 7))
			r.publish(names("c", 1, 3)...)
			r.purgeBelow(11)
			first.stepUntil("the expiry gap over c-1..3 marked", srStepLimit, srMarkedAt(first, 10))
			if !gapOver(r, 8, 10) {
				t.Fatalf("no gap over c-1..3 before the restore: %v", r.gapsOn(r.a))
			}
			r.publish(names("d", 1, 4)...)
			first.stepUntil("d-1..4 marked", srStepLimit, srMarkedAt(first, 14))
			late := r.a.backup()
			r.publish(names("e", 1, 3)...)
			first.stepUntil("e-1..3 marked", srStepLimit, srMarkedAt(first, 17))
			r.wantStored(fakeBus, 0, 3, 4, 4, 3)

			order.restore(r.cluster, early, late)
			if lacking := r.lacking(r.a, r.msgs); len(lacking) == 0 {
				t.Fatal("the restore removed nothing, so the case judges nothing")
			}
			bus, gaps := r.inserts(fakeBus), r.inserts(fakeGaps)
			cold := r.driver(rigTiming(), r.a)
			srMustCatchUp(cold)
			r.lacksNone(r.a)
			if !gapOver(r, 8, 10) {
				t.Errorf("no gap over c-1..3 after the cold start: %v", r.gapsOn(r.a))
			}
			r.wantStored(fakeGaps, gaps, 1)
			r.wantStored(fakeBus, bus, 7)
		})
	}
}

// A ClickHouse restore of every table under a running writer, between a round's store check and
// its mark, between two rounds, and between two rounds of a catch-up. The next round's store
// check finds the restore through the newest mark's canaries or, where the mark was appended over
// rows inserted after the restore, through its prev_canaries; setup then starts below the
// restored-away rows and reads them again.
func TestAStoreRestoreUnderARunningWriterIsFound(t *testing.T) {
	t.Parallel()
	t.Run("between a round's store check and its mark", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, "check-to-mark", "only")
		w := r.driver(rigTiming(), r.a)
		r.publish(names("a", 1, 3)...)
		w.stepUntil("a-1..3 marked", srStepLimit, srMarkedAt(w, 3))
		saved := r.a.backup()
		r.publish(names("b", 1, 4)...)
		w.stepUntil("b-1..4 marked", srStepLimit, srMarkedAt(w, 7))
		r.publish(names("c", 1, 2)...)
		bus := r.inserts(fakeBus)
		restored := w.restoreAt(func(at insertPoint) bool { return at.loop == loopRound && at.table == "bus" && at.quorum > 0 }, saved)
		if err := w.step(); err != nil {
			t.Fatalf("the round over c-1..2: %v", err)
		}
		if !restored() {
			t.Fatal("the round sent no insert to restore before")
		}
		w.writer.hooks = hooks{}
		if v := w.writer.view(); v.p != 9 || v.newest == nil || v.newest.through != 9 {
			t.Errorf("the round over c-1..2 left p %d and its newest mark %+v, want its own mark at 9 over rows inserted after the restore", v.p, v.newest)
		}
		srMustCatchUp(w)
		r.lacksNone(r.a)
		r.wantStored(fakeBus, bus, 2, 6)
	})
	t.Run("between two rounds", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, "between-rounds", "only")
		w := r.driver(rigTiming(), r.a)
		r.publish(names("a", 1, 3)...)
		w.stepUntil("a-1..3 marked", srStepLimit, srMarkedAt(w, 3))
		saved := r.a.backup()
		r.publish(names("late", 1, 2)...)
		w.stepUntil("late-1..2 marked", srStepLimit, srMarkedAt(w, 5))
		r.cluster.restore(saved)
		if lacking := r.lacking(r.a, r.msgs); len(lacking) != 2 {
			t.Fatalf("after the restore %v lack, want late-1..2", lacking)
		}
		r.publish(names("after", 1, 1)...)
		bus := r.inserts(fakeBus)
		srMustCatchUp(w)
		r.lacksNone(r.a)
		if gaps := r.gapsOn(r.a); len(gaps) > 0 {
			t.Errorf("gaps %v, want none: the stream holds every message", gaps)
		}
		r.wantStored(fakeBus, bus, 3)
	})
	t.Run("inside a catch-up of several rounds", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, "catch-up", "only")
		w := r.driver(rigTiming(), r.a)
		r.publish(names("a", 1, 3)...)
		w.stepUntil("a-1..3 marked", srStepLimit, srMarkedAt(w, 3))
		saved := r.a.backup()
		r.publish(names("b", 1, 600)...)
		bus := r.inserts(fakeBus)
		if err := w.step(); err != nil {
			t.Fatalf("the catch-up's first round: %v", err)
		}
		if got := r.storedSince(fakeBus, bus); !slices.Equal(got, []int{fetchBatch}) {
			t.Fatalf("the catch-up's first round stored %v rows, want one batch of %d", got, fetchBatch)
		}
		r.cluster.restore(saved)
		srMustCatchUp(w)
		r.lacksNone(r.a)
		r.wantStored(fakeBus, bus, fetchBatch, fetchBatch, fetchBatch, 600-2*fetchBatch)
	})
}

// A gap row rolled back while the writer is down, with Keeper keeping the block history of every
// insert since: the cold start finds the gap canary of the newest marks missing, takes the mark
// below the gap and writes the same gap row again, which lands because no insert is deduplicated.
func TestAGapRolledBackWhileTheWriterIsDownIsWrittenAgain(t *testing.T) {
	t.Parallel()
	r := newRig(t, "rolled-back-gap", "only")
	first := r.driver(rigTiming(), r.a)
	r.publish(names("a", 1, 3)...)
	first.stepUntil("a-1..3 marked", srStepLimit, srMarkedAt(first, 3))
	r.publish(names("b", 1, 4)...)
	first.stepUntil("b-1..4 marked", srStepLimit, srMarkedAt(first, 7))
	saved := r.a.backup()
	r.publish(names("c", 1, 3)...)
	r.purgeBelow(11)
	first.stepUntil("the expiry gap over c-1..3 marked", srStepLimit, srMarkedAt(first, 10))
	if !gapOver(r, 8, 10) {
		t.Fatalf("no gap over c-1..3 before the rollback: %v", r.gapsOn(r.a))
	}
	r.publish(names("d", 1, 2)...)
	first.stepUntil("d-1..2 marked", srStepLimit, srMarkedAt(first, 12))

	r.cluster.restoreKeepingBlockHistory(saved, fakeGaps)
	if gaps := r.gapsOn(r.a); len(gaps) > 0 {
		t.Fatalf("the rollback left gaps %v", gaps)
	}
	gaps := r.cluster.inserts(fakeGaps)
	cold := r.driver(rigTiming(), r.a)
	srMustCatchUp(cold)
	r.lacksNone(r.a)
	if !gapOver(r, 8, 10) {
		t.Errorf("no gap over c-1..3 after the cold start: %v", r.gapsOn(r.a))
	}
	again := r.cluster.inserts(fakeGaps)[len(gaps):]
	if len(again) != 1 || again[0].Rows != 1 || again[0].Quorum == 0 || again[0].Code != 0 || !again[0].Stored || again[0].Deduplicated {
		t.Errorf("the cold start's inserts into events.gaps were %+v, want one quorum insert of the gap row that left a part", again)
	}
}

// A ClickHouse restore lands between setup's choice of a mark and its start mark: the restore
// removes the chosen mark's batch, and setup appends the start mark over it and stops. The start
// mark names the chosen mark's canaries, so the next process's setup finds both marks invalid,
// starts below them and reads the batch again.
func TestARestoreBetweenSetupsChoiceAndItsStartMarkIsFoundAtTheNextStart(t *testing.T) {
	t.Parallel()
	r := newRig(t, "before-start-mark", "only")
	first := r.driver(rigTiming(), r.a)
	r.publish(names("a", 1, 3)...)
	first.stepUntil("a-1..3 marked", srStepLimit, srMarkedAt(first, 3))
	saved := r.a.backup()
	r.publish(names("b", 1, 4)...)
	first.stepUntil("b-1..4 marked", srStepLimit, srMarkedAt(first, 7))

	second := r.driver(rigTiming(), r.a)
	restored := second.restoreAt(func(at insertPoint) bool { return at.loop == loopSetup && at.table == "writer_marks" }, saved, fakeBus, fakeItems)
	if err := second.setupNow(); err != nil {
		t.Fatal(err)
	}
	if !restored() {
		t.Fatal("setup appended no start mark to restore before")
	}
	if v := second.writer.view(); v.p != 7 {
		t.Fatalf("setup chose p %d, want the mark at 7", v.p)
	}
	if lacking := r.lacking(r.a, r.msgs); len(lacking) != 4 {
		t.Fatalf("after the restore %v lack, want b-1..4", lacking)
	}

	bus := r.inserts(fakeBus)
	cold := r.driver(rigTiming(), r.a)
	srMustCatchUp(cold)
	r.lacksNone(r.a)
	r.wantStored(fakeBus, bus, 4)
}

// As above, with setup writing a gap before its start mark: the stream was restored under its id
// over a mark's through, so setup writes the "stream restored" gap and its start mark claims it
// beside the chosen mark's canaries. The next process's setup still finds the start mark invalid
// and reads the restored-away batch again, and the gap stays.
func TestARestoreBeforeAStartMarkThatClaimsASetupGapIsFoundAtTheNextStart(t *testing.T) {
	t.Parallel()
	r := newRig(t, "start-mark-gap", "only")
	first := r.driver(rigTiming(), r.a)
	r.publish(names("a", 1, 3)...)
	first.stepUntil("a-1..3 marked", srStepLimit, srMarkedAt(first, 3))
	saved := r.a.backup()
	r.publish(names("b", 1, 4)...)
	first.stepUntil("b-1..4 marked", srStepLimit, srMarkedAt(first, 7))
	at7 := r.snapshot()
	r.publish(names("c", 1, 2)...)
	first.stepUntil("c-1..2 marked", srStepLimit, srMarkedAt(first, 9))
	r.restore(at7)
	if reused := r.publish(names("n", 1, 2)...); reused[0].seq != 8 {
		t.Fatalf("the restored stream reused sequences from %d, want 8", reused[0].seq)
	}

	second := r.driver(rigTiming(), r.a)
	restored := second.restoreAt(func(at insertPoint) bool { return at.loop == loopSetup && at.table == "writer_marks" }, saved, fakeBus, fakeItems)
	if err := second.setupNow(); err != nil {
		t.Fatal(err)
	}
	if !restored() {
		t.Fatal("setup appended no start mark to restore before")
	}
	setupGap := fakeGap{Stream: r.key(), First: 8, Last: 9, Reason: reasonRestored + endingCountUnknown}
	hasSetupGap := func() bool {
		return slices.ContainsFunc(r.gapsOn(r.a), func(g fakeGap) bool { return g.key() == setupGap.key() })
	}
	if v := second.writer.view(); v.p != 7 || !hasSetupGap() {
		t.Fatalf("setup chose p %d with gaps %v, want the mark at 7 and the gap %s", v.p, r.gapsOn(r.a), setupGap.key())
	}

	bus := r.inserts(fakeBus)
	cold := r.driver(rigTiming(), r.a)
	srMustCatchUp(cold)
	r.lacksNone(r.a)
	if !hasSetupGap() {
		t.Errorf("the gap %s is gone: %v", setupGap.key(), r.gapsOn(r.a))
	}
	r.wantStored(fakeBus, bus, 6)
}

// Two gap rows inserted in one round: a deleted-sequence gap the round before could not insert,
// which this round inserts first, and an expiry gap the round finds during its read and inserts
// after. events.gaps is then restored to a point between the two inserts, so only the expiry gap
// is gone. The round's mark names both, so the cold start finds it invalid and writes the expiry
// gap again: both gaps are present, over messages that expired before any insert stored them.
func TestTwoGapRowsOfOneRoundArePresentAfterAGapsRestoreBetweenThem(t *testing.T) {
	t.Parallel()
	r := newRig(t, "two-gaps", "only")
	w := r.driver(rigTiming(), r.a)
	r.publish(names("a", 1, 3)...)
	w.stepUntil("a-1..3 marked", srStepLimit, srMarkedAt(w, 3))
	r.publish(names("x", 1, 5)...)
	r.publish(names("y", 1, 3)...)
	deleted := r.publish(names("z", 1, 1)...)[0]
	r.publish(names("w", 1, 1)...)
	r.deleteMsg(deleted.seq)

	r.a.refuseInserts(fakeBus, fakeGaps)
	bus := r.inserts(fakeBus)
	if out, err := w.roundNow(); err != nil || out.mark != noInsertMark {
		t.Fatalf("the round with every row refused: %+v, %v; want its no-insert mark", out, err)
	}
	if got := r.storedSince(fakeBus, bus); len(got) > 0 {
		t.Fatalf("the refused round stored %v rows, want none", got)
	}
	if v := w.writer.view(); len(v.gaps) != 1 || v.gaps[0].first != deleted.seq || v.gaps[0].last != deleted.seq {
		t.Fatalf("the refused round holds gaps %v, want the deleted sequence %d", v.gaps, deleted.seq)
	}
	r.a.takeInserts(fakeBus, fakeGaps)

	purged, quorumGaps := false, 0
	var between fakeBackup
	w.writer.hooks = hooks{
		beforeGet: func(_ context.Context, at getPoint) {
			if !purged && at.loop == loopRound {
				purged = true
				r.purgeBelow(9)
			}
		},
		beforeInsert: func(_ context.Context, at insertPoint) {
			if at.loop == loopRound && at.table == "gaps" && at.quorum > 0 {
				if quorumGaps++; quorumGaps == 2 {
					between = r.a.backup()
				}
			}
		},
	}
	bus = r.inserts(fakeBus)
	out, err := w.roundNow()
	w.writer.hooks = hooks{}
	if err != nil || out.mark != roundMark || quorumGaps != 2 {
		t.Fatalf("the round that inserts both gaps: %+v, %v, %d quorum inserts into events.gaps; want its mark after two", out, err, quorumGaps)
	}
	r.wantStored(fakeBus, bus, 4)

	r.cluster.restore(between, fakeGaps)
	if !gapOver(r, deleted.seq, deleted.seq) || gapOver(r, 4, 8) {
		t.Fatalf("the restore to between the two inserts left gaps %v, want the deleted sequence's alone", r.gapsOn(r.a))
	}
	cold := r.driver(rigTiming(), r.a)
	srMustCatchUp(cold)
	if !gapOver(r, deleted.seq, deleted.seq) || !gapOver(r, 4, 8) {
		t.Errorf("after the cold start gaps are %v, want one over x-1..5 (4..8) and one over %d", r.gapsOn(r.a), deleted.seq)
	}
	r.lacksNone(r.a)
}

// srGapThreeBelow builds the stream and store of the gap claimed three marks below the top: a
// mark at 10, the expiry gap [11, 20] and its mark, then three batches marked each in its round,
// with the writer restarted after the gap's mark when restart is set. It returns the backup taken
// before the gap.
func srGapThreeBelow(t *testing.T, r *rig, restart bool) fakeBackup {
	t.Helper()
	w := r.driver(rigTiming(), r.a)
	r.publish(names("x", 1, 10)...)
	w.stepUntil("x-1..10 marked", srStepLimit, srMarkedAt(w, 10))
	saved := r.a.backup()
	r.publish(names("y", 1, 10)...)
	r.purgeBelow(21)
	w.stepUntil("the expiry gap over y-1..10 marked", srStepLimit, srMarkedAt(w, 20))
	if !gapOver(r, 11, 20) {
		t.Fatalf("no gap over y-1..10: %v", r.gapsOn(r.a))
	}
	if restart {
		w = r.driver(rigTiming(), r.a)
	}
	for i := 1; i <= 3; i++ {
		r.publish(names(fmt.Sprintf("z%d", i), 1, 3)...)
		w.stepUntil(fmt.Sprintf("z%d-1..3 marked", i), srStepLimit, srMarkedAt(w, uint64(20+3*i)))
	}
	return saved
}

// The expiry gap [11, 20] claimed three marks below the top, with later rounds inserting batches,
// and events.gaps restored to before the gap: every mark since names the gap among its canaries,
// so a restart finds them invalid, takes the mark below the gap and writes it again.
func TestAGapClaimedThreeMarksBelowTheTopIsWrittenAgainAfterAGapsRestore(t *testing.T) {
	t.Parallel()
	r := newRig(t, "gap-three-below", "only")
	saved := srGapThreeBelow(t, r, false)
	r.cluster.restore(saved, fakeGaps)
	if gapOver(r, 11, 20) {
		t.Fatal("the restore kept the gap over y-1..10")
	}
	gaps := r.inserts(fakeGaps)
	restarted := r.driver(rigTiming(), r.a)
	srMustCatchUp(restarted)
	r.lacksNone(r.a)
	r.wantStored(fakeGaps, gaps, 1)
}

// As above across a writer restart after the gap's mark: the new process's start mark carries the
// chosen mark's canaries, the gap's among them, so its marks still name the gap.
func TestAGapClaimedBeforeAWriterRestartIsWrittenAgainAfterAGapsRestore(t *testing.T) {
	t.Parallel()
	r := newRig(t, "gap-before-restart", "only")
	saved := srGapThreeBelow(t, r, true)
	r.cluster.restore(saved, fakeGaps)
	if gapOver(r, 11, 20) {
		t.Fatal("the restore kept the gap over y-1..10")
	}
	gaps := r.inserts(fakeGaps)
	restarted := r.driver(rigTiming(), r.a)
	srMustCatchUp(restarted)
	r.lacksNone(r.a)
	r.wantStored(fakeGaps, gaps, 1)
}

// A writer that marked old-1..256 with old-300 seen ends before it stores more; the stream is
// restored under its id to 280 and new messages take 281..300. The next setup writes the
// "stream restored" gap from the chosen mark's seen and its start mark claims it; events.gaps is
// then restored to before that gap. The start mark names the gap, so the next process finds it
// invalid, takes the mark at 256 again and writes the gap again: the replaced old-281..300 are in
// a gap.
func TestASetupGapOverARestoredStreamIsWrittenAgainAfterAGapsRestore(t *testing.T) {
	t.Parallel()
	r := newRig(t, "setup-gap", "only")
	first := r.driver(rigTiming(), r.a)
	r.publish(names("old", 1, 280)...)
	at280 := r.snapshot()
	r.publish(names("old", 281, 300)...)
	first.stepUntil("old-1..256 marked", srStepLimit, srMarkedAt(first, fetchBatch))
	if v := first.writer.view(); v.newest.seen != 300 {
		t.Fatalf("the mark at %d holds seen %d, want 300", fetchBatch, v.newest.seen)
	}
	// A crash after the next read leaves the store as it is here.
	saved := r.a.backup()
	r.restore(at280)
	r.publish(names("new", 281, 300)...)

	second := r.driver(rigTiming(), r.a)
	if err := second.setupNow(); err != nil {
		t.Fatal(err)
	}
	if !gapOver(r, fetchBatch+1, 300) {
		t.Errorf("setup wrote no gap over %d..300: %v", fetchBatch+1, r.gapsOn(r.a))
	}
	r.cluster.restore(saved, fakeGaps)
	if gaps := r.gapsOn(r.a); len(gaps) > 0 {
		t.Fatalf("the restore left gaps %v", gaps)
	}

	bus, gaps := r.inserts(fakeBus), r.inserts(fakeGaps)
	third := r.driver(rigTiming(), r.a)
	srMustCatchUp(third)
	r.lacksNone(r.a)
	r.wantStored(fakeGaps, gaps, 1)
	r.wantStored(fakeBus, bus, 300-fetchBatch)
}

// Two writers across an events.bus restore: writer B's earlier batch is in the backup, writer A's
// batch and B's next batch come after it, and B's insert of that next batch lands after the
// restore. This documents residual (f), a ClickHouse restore under running writers against the
// restore procedure: it records what each writer and a cold start then hold, and asserts nothing.
// A batch's canaries are its first and last key, which a single writer's restore cannot split, so
// only another writer's, or this writer's tail's, copy of the same rows can put both back.
func TestABusRestoreUnderTwoWritersIsRecorded(t *testing.T) {
	t.Parallel()
	r := newRig(t, "two-writers", "only")
	a, b := r.driver(rigTiming(), r.a), r.driver(rigTiming(), r.a)
	r.publish(names("m", 1, 3)...)
	b.stepUntil("B's earlier batch marked", srStepLimit, srMarkedAt(b, 3))
	saved := r.a.backup()
	r.publish(names("m", 4, 6)...)
	a.stepUntil("A's batch marked", srStepLimit, srMarkedAt(a, 6))
	r.publish(names("m", 7, 9)...)
	restored := b.restoreAt(func(at insertPoint) bool { return at.loop == loopRound && at.table == "bus" && at.quorum > 0 }, saved, fakeBus, fakeItems)
	if err := b.step(); err != nil {
		t.Logf("B's round over its next batch: %v", err)
	}
	b.writer.hooks = hooks{}
	var bThrough uint64
	if newest := b.writer.view().newest; newest != nil {
		bThrough = newest.through
	}
	t.Logf("restored before B's insert: %t; B's newest mark at %d; lacking after B's insert %v", restored(), bThrough, r.lacking(r.a, r.msgs))
	for _, d := range []*driver{a, b} {
		if err := d.step(); err != nil {
			t.Logf("a step after the restore: %v", err)
		}
	}
	t.Logf("A at p %d, B at p %d; lacking %v", a.writer.view().p, b.writer.view().p, r.lacking(r.a, r.msgs))
	cold := r.driver(rigTiming(), r.a)
	caught := srCatchUp(cold)
	v := cold.writer.view()
	chosenBy := "none"
	if v.newest != nil {
		switch v.newest.writer {
		case a.writer.id:
			chosenBy = "A"
		case b.writer.id:
			chosenBy = "B"
		case cold.writer.id:
			chosenBy = "the cold start"
		}
	}
	t.Logf("cold start: caught up %t, p %d, newest mark by %s; lacking %v; gaps %v", caught, v.p, chosenBy, r.lacking(r.a, r.msgs), r.gapsOn(r.a))
}

// A gap written before a return to setup: step 2.4 inserts an expiry gap and p passes it, the
// round's batch then reaches no address, so the round appends the "no insert lands" mark, and a
// later round's mark lands with no gap of its own. With events.gaps alone restored to before the
// expiry gap, the chain names the gap through the "no insert lands" mark, so the next setup finds
// it invalid and writes the range again. Control: the same with no restore, where the gap is
// written once.
func TestAGapBeforeANoInsertMarkIsWrittenAgainAfterAGapsRestore(t *testing.T) {
	t.Parallel()
	for _, restore := range []bool{true, false} {
		name := "gaps restored"
		if !restore {
			name = "control: no restore"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, "no-insert-gap", "only")
			w := r.driver(rigTiming(), r.a)
			r.publish(names("a", 1, 3)...)
			w.stepUntil("a-1..3 marked", srStepLimit, srMarkedAt(w, 3))
			saved := r.a.backup()
			r.publish(names("b", 1, 4)...)
			r.publish(names("c", 1, 3)...)
			r.purgeBelow(8)

			r.a.refuseInserts(fakeBus)
			bus, gaps := r.inserts(fakeBus), r.inserts(fakeGaps)
			out, err := w.roundNow()
			if err != nil || out.mark != noInsertMark || w.writer.view().p != 7 {
				t.Fatalf("the round whose batch reached no address: %+v, %v, p %d; want its no-insert mark with p past the gap at 7", out, err, w.writer.view().p)
			}
			r.wantStored(fakeGaps, gaps, 1)
			if got := r.storedSince(fakeBus, bus); len(got) > 0 {
				t.Fatalf("the refused batch stored %v rows, want none", got)
			}
			r.a.takeInserts(fakeBus)
			if out, err := w.roundNow(); err != nil || out.mark != roundMark || w.writer.view().p != 10 {
				t.Fatalf("the round after the refusal: %+v, %v, p %d; want its mark at 10", out, err, w.writer.view().p)
			}
			r.wantStored(fakeGaps, gaps, 1)
			r.wantStored(fakeBus, bus, 3)

			if restore {
				r.cluster.restore(saved, fakeGaps)
				if gapOver(r, 4, 7) {
					t.Fatal("the restore kept the gap over b-1..4")
				}
			}
			srMustCatchUp(w)
			r.lacksNone(r.a)
			restoredFound := slices.ContainsFunc(w.errs, func(err error) bool { return errors.Is(err, errStoreRestored) })
			if restore {
				if !restoredFound {
					t.Errorf("no round went back to setup for the restore: errors %v", w.errs)
				}
				r.wantStored(fakeGaps, gaps, 1, 1)
				r.wantStored(fakeBus, bus, 3, 3)
			} else {
				if len(w.errs) > 0 {
					t.Errorf("rounds went back to setup with nothing restored: %v", w.errs)
				}
				r.wantStored(fakeGaps, gaps, 1)
				r.wantStored(fakeBus, bus, 3)
			}
		})
	}
}
