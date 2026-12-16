//go:build unix

package main

import (
	"context"
	"maps"
	"slices"
	"strconv"
	"testing"
	"time"
)

// lagTiming is rigTiming with the lag cases' own waits: the catch-up and the tail's pace at 50 ms,
// and a replica's identification and every request bounded short.
func lagTiming() timing {
	tm := rigTiming()
	tm.catchUpRetry = 50 * time.Millisecond
	tm.tailPace = 50 * time.Millisecond
	tm.replicaWait = time.Second
	tm.requestWait = 5 * time.Second
	return tm
}

// busInsertsSince is every events.bus insert the replicas answered after the first n.
func busInsertsSince(c *fakeCluster, n int) []fakeInsert {
	return c.inserts(fakeBus)[n:]
}

// requireRows fails the test unless there is an insert and each carried exactly the given number
// of rows: the case relies on one read being one batch.
func requireRows(t *testing.T, what string, inserts []fakeInsert, rows int) {
	t.Helper()
	if len(inserts) == 0 {
		t.Fatalf("%s: no events.bus insert", what)
	}
	for _, insert := range inserts {
		if insert.Rows != rows {
			t.Fatalf("%s: an events.bus insert on %s carried %d rows, want %d (one batch): %+v", what, insert.Replica, insert.Rows, rows, inserts)
		}
	}
}

// blockNextBusPart makes r fail its fetch of the next events.bus part the cluster writes, as the
// failpoint replicated_queue_fail_next_entry does on that entry. Each events.bus part the fakes
// stored took the next block, so the next part's block is their count.
func blockNextBusPart(c *fakeCluster, r *fakeReplica) {
	next := uint64(0)
	for _, insert := range c.inserts(fakeBus) {
		if insert.Stored {
			next++
		}
	}
	r.blockFetch(fakeBus, next)
}

// holds reports whether r holds raw in events.bus FINAL.
func holds(r *fakeReplica, raw string) func() bool {
	return func() bool { return r.raws()[raw] > 0 }
}

// lagFetch is what the second replica fetches while a case lags it.
type lagFetch int

const (
	// lagFetchAll: nothing stopped, the control.
	lagFetchAll lagFetch = iota
	// lagFetchNoBus: SYSTEM STOP FETCHES on events.bus alone.
	lagFetchNoBus
	// lagFetchNone: SYSTEM STOP FETCHES on every table, a frozen replica.
	lagFetchNone
)

func (f lagFetch) String() string {
	return [...]string{"fetching", "bus fetches stopped", "frozen"}[f]
}

func (f lagFetch) apply(r *fakeReplica) {
	switch f {
	case lagFetchNoBus:
		r.stopFetches(fakeBus)
	case lagFetchNone:
		r.stopFetches()
	}
}

// lagMove is how the writer reaches the second replica once the first is lost.
type lagMove int

const (
	// lagFailover: the running writer goes on, the first replica unreachable.
	lagFailover lagMove = iota
	// lagColdStart: the writer process ends, and a new one starts with the first unreachable.
	lagColdStart
)

func (m lagMove) String() string {
	return [...]string{"failover", "cold start"}[m]
}

// move loses the first replica and returns the driver that runs on: d itself, or a new writer
// process over the same addresses.
func move(s *rig, m lagMove, d *driver, first, second *fakeReplica) *driver {
	first.down()
	if m == lagColdStart {
		return s.driver(d.timing, first, second)
	}
	return d
}

// lagAcrossRestore stores prefix-1..stored with quorum, lags the second replica as fetch says,
// has the writer read prefix-(stored+1)..(stored+lagged) in one round, restores the stream under
// its id to prefix-stored, publishes new messages at the reused sequences, loses the first
// replica, moves the writer as m says, and stores one more batch. It returns the second replica,
// the lagged payloads, every payload published, and those the stream still holds.
func lagAcrossRestore(t *testing.T, prefix string, stored, lagged int, fetch lagFetch, m lagMove) (s *rig, second *fakeReplica, laggedRaws, named, inStream []string) {
	t.Helper()
	s = newRig(t, "lag")
	c := s.cluster
	first := c.replica("first")
	second = c.replica("second")
	before := names(prefix, 1, stored)
	s.publishOnce(before...)
	snapshot := snapshotStream(t, s.nc)
	d := s.driver(lagTiming(), first, second)
	d.mustUntil("a mark over "+prefix+"-"+strconv.Itoa(stored), 4, d.markedAt(uint64(stored)))

	fetch.apply(second)
	laggedRaws = names(prefix, stored+1, stored+lagged)
	s.publishOnce(laggedRaws...)
	n := len(c.inserts(fakeBus))
	if err := d.step(); err != nil {
		t.Fatalf("the round that read the lagged batch: %v", err)
	}
	requireRows(t, "the round that read "+laggedRaws[0]+".."+laggedRaws[len(laggedRaws)-1], busInsertsSince(c, n), lagged)

	restoreStream(t, s.nc, s.js, snapshot)
	newer := names("new", stored+1, stored+lagged+1)
	s.publishOnce(newer...)
	d = move(s, m, d, first, second)
	s.publishOnce("after")
	d.until(12, holds(second, "after"))

	named = append(append(append(slices.Clone(before), laggedRaws...), newer...), "after")
	inStream = append(append(slices.Clone(before), newer...), "after")
	return s, second, laggedRaws, named, inStream
}

// A replica whose events.bus fetches stopped answers while the quorum fails, so rule 7's fallback
// gives it the batch itself. A same-id restore then replaces part of that batch in the stream, and
// once the first replica is unreachable the second must still hold the replaced rows, not only the
// gap the marks lead setup to write over them.
func TestALaggingReplicaHoldsTheRowsAStreamRestoreReplaced(t *testing.T) {
	s := newRig(t, "lag")
	c := s.cluster
	first, second := c.replica("first"), c.replica("second")
	second.stopFetches(fakeBus)
	old := names("old", 1, 5)
	s.publishOnce(old[:3]...)
	snapshot := snapshotStream(t, s.nc)
	s.publishOnce(old[3:]...)
	d := s.driver(lagTiming(), first, second)
	if err := d.step(); err != nil {
		t.Fatalf("the first round: %v", err)
	}
	requireRows(t, "the first round", c.inserts(fakeBus), len(old))

	restoreStream(t, s.nc, s.js, snapshot)
	newer := names("new", 4, 6)
	s.publishOnce(newer...)
	first.down()
	s.publishOnce("after")
	d.until(12, holds(second, "after"))

	named := append(append(slices.Clone(old), newer...), "after")
	inStream := append(append(slices.Clone(old[:3]), newer...), "after")
	if lacks := s.lacking(second, s.msgsOf(slices.Concat(named, inStream)...)); len(lacks) > 0 {
		t.Errorf("the second lacks %v after the move", lacks)
	}
	if missing := unheldOn(second, s.msgsOf(old...)); len(missing) > 0 {
		t.Errorf("rule 7: the second answered while the quorum failed, yet does not hold %v itself", missing)
	}
}

// A replica frozen on every table answers while every quorum fails, so it takes the batch
// more-6..8 by direct insert. The stream is then restored under its id to more-2, the first
// replica refuses every insert, and a new writer process starts: the second holds more-6..8 or a
// gap over them.
func TestAFrozenReplicaKeepsARestoredRangeWhenTheFirstRefusesInserts(t *testing.T) {
	s := newRig(t, "lag")
	c := s.cluster
	first, second := c.replica("first"), c.replica("second")
	more := names("more", 1, 8)
	s.publishOnce(more[:2]...)
	snapshot := snapshotStream(t, s.nc)
	s.publishOnce(more[2:5]...)
	d := s.driver(lagTiming(), first, second)
	d.mustUntil("a mark over more-5", 4, d.markedAt(5))

	second.stopFetches()
	s.publishOnce(more[5:]...)
	n := len(c.inserts(fakeBus))
	if err := d.step(); err != nil {
		t.Fatalf("the round that read more-6..8: %v", err)
	}
	requireRows(t, "the round that read more-6..8", busInsertsSince(c, n), 3)

	restoreStream(t, s.nc, s.js, snapshot)
	first.refuseInserts()
	d = s.driver(lagTiming(), first, second)
	s.publishOnce("after")
	d.until(12, holds(second, "after"))

	if lacks := s.lacking(second, s.msgsOf(slices.Concat(append(slices.Clone(more), "after"), []string{"more-1", "more-2", "after"})...)); len(lacks) > 0 {
		t.Errorf("the second lacks %v after the move", lacks)
	}
}

// An insert the first replica refuses goes, by rule 7, to the second, which takes the batch
// before the first fetched it. The second is then lost and the first takes inserts again: the
// first must come to hold b-3, c-4 and c-5, which no mark may have claimed while only the second
// held them.
func TestTheFirstHoldsTheBatchesOnlyTheLostSecondTook(t *testing.T) {
	s := newRig(t, "lag")
	c := s.cluster
	first, second := c.replica("first"), c.replica("second")
	s.publishOnce("a-1", "a-2")
	d := s.driver(lagTiming(), first, second)
	d.mustUntil("a mark over a-2", 4, d.markedAt(2))

	first.refuseInserts(fakeBus)
	first.stopFetches(fakeBus)
	s.publishOnce("b-3")
	d.steps(1)
	s.publishOnce("c-4", "c-5")
	d.steps(1)
	taken := []string{"b-3", "c-4", "c-5"}
	if missing := unheldOn(first, s.msgsOf(taken...)); len(missing) != len(taken) {
		t.Fatalf("the first holds some of %v before the second is lost (it lacks only %v); the case needs it without them", taken, missing)
	}
	if missing := unheldOn(second, s.msgsOf(taken...)); len(missing) > 0 {
		t.Fatalf("the second did not take %v while the first refused", missing)
	}

	second.down()
	first.takeInserts(fakeBus)
	first.startFetches(fakeBus)
	s.publishOnce("d-6")
	d.until(12, holds(first, "d-6"))

	if missing := unheldOn(first, s.msgsOf(taken...)); len(missing) > 0 {
		t.Errorf("the first does not hold %v once the second is lost", missing)
	}
	if lacks := s.lacking(first, s.msgsOf([]string{"a-1", "a-2", "b-3", "c-4", "c-5", "d-6"}...)); len(lacks) > 0 {
		t.Errorf("the first lacks %v", lacks)
	}
}

// Two writer processes list the replicas in opposite orders. The first replica's events.bus
// fetches are stopped, and writer b, which lists the second first, reads b-3..b-5. Once the
// second is lost, a new writer on the first must hold b-3..b-5, whether writer b was stopped
// before the loss or still running after it.
func TestANewWriterOnTheFirstHoldsAnotherWritersBatch(t *testing.T) {
	for _, running := range []bool{false, true} {
		name := "the other writer stopped"
		if running {
			name = "the other writer running"
		}
		t.Run(name, func(t *testing.T) {
			s := newRig(t, "lag")
			c := s.cluster
			first, second := c.replica("first"), c.replica("second")
			s.publishOnce("a-1", "a-2")
			a := s.driver(lagTiming(), first, second)
			a.mustUntil("writer a's mark over a-2", 4, a.markedAt(2))

			first.stopFetches(fakeBus)
			b := s.driver(lagTiming(), second, first)
			batch := []string{"b-3", "b-4", "b-5"}
			s.publishOnce(batch...)
			n := len(c.inserts(fakeBus))
			b.steps(1)
			requireRows(t, "writer b's round", busInsertsSince(c, n), 3)

			second.down()
			if running {
				b.steps(3)
			}
			fresh := s.driver(lagTiming(), first)
			s.publishOnce("c-6")
			fresh.until(12, holds(first, "c-6"))

			if missing := unheldOn(first, s.msgsOf(batch...)); len(missing) > 0 {
				t.Errorf("the first does not hold %v after a new writer started on it", missing)
			}
		})
	}
}

// The second replica's events.bus fetches stop while the writer reads old-6..7. The stream is then
// restored under its id to old-5, new-6..8 take the reused sequences, and the first replica is
// lost. The second must hold old-6..7 itself (rule 7). With nothing stopped, the control,
// replication alone puts them there.
func TestTheSecondHoldsLaggedRowsAcrossAStreamRestoreAndAMove(t *testing.T) {
	for _, fetch := range []lagFetch{lagFetchNoBus, lagFetchAll} {
		for _, m := range []lagMove{lagFailover, lagColdStart} {
			t.Run(fetch.String()+", "+m.String(), func(t *testing.T) {
				s, second, lagged, named, inStream := lagAcrossRestore(t, "old", 5, 2, fetch, m)
				if lacks := s.lacking(second, s.msgsOf(slices.Concat(named, inStream)...)); len(lacks) > 0 {
					t.Errorf("the second lacks %v after the move", lacks)
				}
				if missing := unheldOn(second, s.msgsOf(lagged...)); len(missing) > 0 {
					t.Errorf("rule 7: the second does not hold %v itself", missing)
				}
			})
		}
	}
}

// As the case above with the second frozen on every table, so neither its rows nor its marks
// move while the quorum fails: the second must hold old-6..7 itself after the move.
func TestAFrozenSecondHoldsLaggedRowsAcrossAStreamRestoreAndAMove(t *testing.T) {
	for _, m := range []lagMove{lagFailover, lagColdStart} {
		t.Run(m.String(), func(t *testing.T) {
			s, second, lagged, named, inStream := lagAcrossRestore(t, "old", 5, 2, lagFetchNone, m)
			if lacks := s.lacking(second, s.msgsOf(slices.Concat(named, inStream)...)); len(lacks) > 0 {
				t.Errorf("the second lacks %v after the move", lacks)
			}
			if missing := unheldOn(second, s.msgsOf(lagged...)); len(missing) > 0 {
				t.Errorf("rule 7: the frozen second answered while the quorum failed, yet does not hold %v itself", missing)
			}
		})
	}
}

// The stream is restored under its id to b-3 after the writer read b-4 and b-5 while the second
// lagged. With events.bus alone lagging, the second must hold b-4 and b-5 itself; frozen on every
// table, it must hold them or a gap over them; fetching everything is the control.
func TestTheSecondKeepsRowsItLaggedOnBeforeAStreamRestore(t *testing.T) {
	for _, fetch := range []lagFetch{lagFetchNoBus, lagFetchNone, lagFetchAll} {
		for _, m := range []lagMove{lagFailover, lagColdStart} {
			t.Run(fetch.String()+", "+m.String(), func(t *testing.T) {
				s, second, lagged, named, inStream := lagAcrossRestore(t, "b", 3, 2, fetch, m)
				if lacks := s.lacking(second, s.msgsOf(slices.Concat(named, inStream)...)); len(lacks) > 0 {
					t.Errorf("the second lacks %v after the move", lacks)
				}
				if fetch == lagFetchNoBus {
					if missing := unheldOn(second, s.msgsOf(lagged...)); len(missing) > 0 {
						t.Errorf("rule 7: the second does not hold %v itself", missing)
					}
				}
			})
		}
	}
}

// The writer reads b-3..b-5 while the second lags on events.bus, and the first is then lost: the
// second must hold b-3..b-5 after the move. The same holds with the second frozen on every table,
// whose marks then stop with its rows.
func TestTheSecondHoldsABatchItLaggedOnAfterAMove(t *testing.T) {
	for _, fetch := range []lagFetch{lagFetchNoBus, lagFetchNone} {
		for _, m := range []lagMove{lagFailover, lagColdStart} {
			t.Run(fetch.String()+", "+m.String(), func(t *testing.T) {
				s := newRig(t, "lag")
				c := s.cluster
				first, second := c.replica("first"), c.replica("second")
				s.publishOnce("b-1", "b-2")
				d := s.driver(lagTiming(), first, second)
				d.mustUntil("a mark over b-2", 4, d.markedAt(2))

				fetch.apply(second)
				batch := []string{"b-3", "b-4", "b-5"}
				s.publishOnce(batch...)
				n := len(c.inserts(fakeBus))
				d.steps(1)
				requireRows(t, "the round that read b-3..b-5", busInsertsSince(c, n), 3)

				d = move(s, m, d, first, second)
				s.publishOnce("b-6")
				d.until(12, holds(second, "b-6"))

				if missing := unheldOn(second, s.msgsOf(batch...)); len(missing) > 0 {
					t.Errorf("the second does not hold %v after the move", missing)
				}
				if lacks := s.lacking(second, s.msgsOf(names("b", 1, 6)...)); len(lacks) > 0 {
					t.Errorf("the second lacks %v after the move", lacks)
				}
			})
		}
	}
}

// The second replica's events.gaps fetches stop, and g-3 and g-4 expire before the writer reads
// them. The second must hold the expiry gap over 3..4 after the first is lost.
func TestTheSecondHoldsAnExpiryGapItLaggedOnAfterAMove(t *testing.T) {
	for _, m := range []lagMove{lagFailover, lagColdStart} {
		t.Run(m.String(), func(t *testing.T) {
			s := newRig(t, "lag")
			c := s.cluster
			first, second := c.replica("first"), c.replica("second")
			s.publishOnce("g-1", "g-2")
			d := s.driver(lagTiming(), first, second)
			d.mustUntil("a mark over g-2", 4, d.markedAt(2))

			second.stopFetches(fakeGaps)
			s.publishOnce(names("g", 3, 6)...)
			s.purgeBelow(s.seq("g-5"))
			d.steps(1)
			if gaps := first.gapsFinal(); len(gaps) != 1 || gaps[0].First != 3 || gaps[0].Last != 4 {
				t.Fatalf("the round wrote %+v on the first, want the one expiry gap over 3..4", gaps)
			}

			d = move(s, m, d, first, second)
			s.publishOnce("g-7")
			d.until(12, holds(second, "g-7"))

			if !slices.ContainsFunc(second.gapsFinal(), func(g fakeGap) bool { return g.Stream == s.key() && g.First == 3 && g.Last == 4 }) {
				t.Errorf("the second holds no gap over 3..4 after the move: %v", heldGaps(second))
			}
			if lacks := s.lacking(second, s.msgsOf(slices.Concat(names("g", 1, 7), []string{"g-5", "g-6", "g-7"})...)); len(lacks) > 0 {
				t.Errorf("the second lacks %v after the move", lacks)
			}
		})
	}
}

// The second replica is frozen on every table across a same-id restore of the stream, so its
// marks stop before m-4..m-6. A new writer process then starts while the up-to-date first replica
// does not answer: what the second holds, with its rows and gaps, lacks no message.
func TestAColdStartOntoAFrozenReplicaAcrossAStreamRestoreLacksNothing(t *testing.T) {
	s := newRig(t, "lag")
	c := s.cluster
	first, second := c.replica("first"), c.replica("second")
	s.publishOnce("m-1", "m-2", "m-3")
	d := s.driver(lagTiming(), first, second)
	d.mustUntil("a mark over m-3", 4, d.markedAt(3))

	second.stopFetches()
	s.publishOnce("m-4", "m-5")
	snapshot := snapshotStream(t, s.nc)
	s.publishOnce("m-6")
	n := len(c.inserts(fakeBus))
	d.steps(1)
	requireRows(t, "the round that read m-4..m-6", busInsertsSince(c, n), 3)

	restoreStream(t, s.nc, s.js, snapshot)
	newer := names("new", 6, 8)
	s.publishOnce(newer...)
	d.steps(3)

	first.down()
	cold := s.driver(lagTiming(), first, second)
	s.publishOnce("after")
	cold.until(12, holds(second, "after"))

	named := append(append(names("m", 1, 6), newer...), "after")
	inStream := append(append(names("m", 1, 5), newer...), "after")
	if lacks := s.lacking(second, s.msgsOf(slices.Concat(named, inStream)...)); len(lacks) > 0 {
		t.Errorf("the second lacks %v after the cold start", lacks)
	}
}

// The source replica is lost while the survivor's queue still holds the newest parts: the
// survivor fetched nothing of k-3..k-5 before the loss, and its queue runs again only after.
// The running writer must leave the survivor lacking nothing.
func TestTheSurvivorOfALostSourceLacksNothingItsQueueHeld(t *testing.T) {
	s := newRig(t, "lag")
	c := s.cluster
	source, survivor := c.replica("source"), c.replica("survivor")
	s.publishOnce("k-1", "k-2")
	d := s.driver(lagTiming(), source, survivor)
	d.mustUntil("a mark over k-2", 4, d.markedAt(2))

	survivor.stopFetches(fakeBus)
	s.publishOnce("k-3", "k-4", "k-5")
	n := len(c.inserts(fakeBus))
	d.steps(1)
	requireRows(t, "the round that read k-3..k-5", busInsertsSince(c, n), 3)

	source.down()
	survivor.startFetches(fakeBus)
	s.publishOnce("k-6")
	d.until(12, holds(survivor, "k-6"))

	if lacks := s.lacking(survivor, s.msgsOf(names("k", 1, 6)...)); len(lacks) > 0 {
		t.Errorf("the survivor lacks %v", lacks)
	}
}

// The second replica, a clone, cannot fetch the part of an earlier batch p1-1..p1-20 while it
// fetches every newer part. Once p1's messages leave the stream and the first replica is lost,
// the running writer must leave the clone holding p1-1..p1-20 or a gap over them.
func TestACloneMissingAnEarlierPartHoldsItsRowsAfterAMove(t *testing.T) {
	s := newRig(t, "lag")
	c := s.cluster
	first, clone := c.replica("first"), c.replica("clone")
	s.publishOnce("base-1", "base-2")
	d := s.driver(lagTiming(), first, clone)
	d.mustUntil("a mark over base-2", 4, d.markedAt(2))

	armed := true
	d.writer.hooks.beforeInsert = func(_ context.Context, at insertPoint) {
		if armed && at.table == fakeBus {
			armed = false
			blockNextBusPart(c, clone)
		}
	}
	p1 := names("p1", 1, 20)
	s.publishOnce(p1...)
	n := len(c.inserts(fakeBus))
	d.steps(1)
	requireRows(t, "the round that read p1", busInsertsSince(c, n), len(p1))
	for _, batch := range [][]string{names("p2", 1, 5), names("p3", 1, 5)} {
		s.publishOnce(batch...)
		d.steps(2)
	}
	s.purgeBelow(s.seq("p2-1"))

	first.down()
	s.publishOnce("after")
	d.until(12, holds(clone, "after"))

	if lacks := s.lacking(clone, s.msgsOf(slices.Concat(p1, append(append(names("p2", 1, 5), names("p3", 1, 5)...), "after"))...)); len(lacks) > 0 {
		t.Errorf("the clone lacks %v after the move", lacks)
	}
}

// The failpoint replicated_queue_fail_next_entry holds the second replica's fetch of one part,
// w1's, while it fetches the newer parts w2 and w3 of the same table. Once w1's messages leave
// the stream and the first replica is lost, a new writer process must find w1 on the second or
// in a gap there.
func TestAPartAFailpointHeldIsOnTheSurvivorAfterAColdStart(t *testing.T) {
	s := newRig(t, "lag")
	c := s.cluster
	first, second := c.replica("first"), c.replica("second")
	s.publishOnce("base-1", "base-2")
	d := s.driver(lagTiming(), first, second)
	d.mustUntil("a mark over base-2", 4, d.markedAt(2))

	armed := true
	d.writer.hooks.beforeInsert = func(_ context.Context, at insertPoint) {
		if armed && at.table == fakeBus {
			armed = false
			blockNextBusPart(c, second)
		}
	}
	w1 := names("w1", 1, 3)
	s.publishOnce(w1...)
	n := len(c.inserts(fakeBus))
	d.steps(1)
	requireRows(t, "the round that read w1", busInsertsSince(c, n), len(w1))
	for _, batch := range [][]string{names("w2", 1, 3), names("w3", 1, 3)} {
		s.publishOnce(batch...)
		d.steps(2)
	}
	s.purgeBelow(s.seq("w2-1"))

	first.down()
	cold := s.driver(lagTiming(), first, second)
	s.publishOnce("after")
	cold.until(12, holds(second, "after"))

	if lacks := s.lacking(second, s.msgsOf(slices.Concat(w1, append(append(names("w2", 1, 3), names("w3", 1, 3)...), "after"))...)); len(lacks) > 0 {
		t.Errorf("the second lacks %v after the cold start", lacks)
	}
}

// The second replica is frozen on every table but answers: rule 7 sends it every row of the
// batch the quorum could not take, by direct insert.
func TestAFrozenReplicaThatAnswersTakesEveryRowByDirectInsert(t *testing.T) {
	s := newRig(t, "lag")
	c := s.cluster
	first, second := c.replica("first"), c.replica("second")
	second.stopFetches()
	batch := names("f", 1, 3)
	s.publishOnce(batch...)
	d := s.driver(lagTiming(), first, second)
	d.steps(1)
	requireRows(t, "the first round", c.inserts(fakeBus), len(batch))

	if missing := unheldOn(second, s.msgsOf(batch...)); len(missing) > 0 {
		t.Errorf("the frozen second does not hold %v", missing)
	}
	direct := slices.ContainsFunc(c.inserts(fakeBus), func(insert fakeInsert) bool {
		return insert.Replica == "second" && insert.Quorum == 0 && insert.Code == 0 && insert.Stored
	})
	if !direct {
		t.Errorf("no plain insert reached the second: %+v", c.inserts(fakeBus))
	}
}

// While the second replica is down, rule 7 stores r-3..r-5 on the first alone. The second comes
// back unable to fetch that part, and quorum batches land on top. Once r-3..r-5 leave the stream
// and the first is lost, the second must hold them or a gap over them: no mark may pass rows only
// rule 7 stored.
func TestNoMarkPassesRowsOnlyRule7Stored(t *testing.T) {
	s := newRig(t, "lag")
	c := s.cluster
	first, second := c.replica("first"), c.replica("second")
	s.publishOnce("m-1", "m-2")
	d := s.driver(lagTiming(), first, second)
	d.mustUntil("a mark over m-2", 4, d.markedAt(2))

	second.down()
	rule7 := []string{"r-3", "r-4", "r-5"}
	s.publishOnce(rule7...)
	n := len(c.inserts(fakeBus))
	d.steps(1)
	requireRows(t, "the round that read r-3..r-5", busInsertsSince(c, n), 3)
	second.blockFetch(fakeBus, c.busBlocks("r-3")...)
	second.up()

	for _, batch := range [][]string{names("q", 6, 8), names("q", 9, 11), names("q", 12, 14)} {
		s.publishOnce(batch...)
		d.steps(2)
	}
	d.mustUntil("a mark over q-14", 4, d.markedAt(s.seq("q-14")))
	s.purgeBelow(s.seq("q-6"))

	first.down()
	s.publishOnce("after")
	d.until(12, holds(second, "after"))

	if lacks := s.lacking(second, s.msgsOf(slices.Concat(rule7, append(names("q", 6, 14), "after"))...)); len(lacks) > 0 {
		t.Errorf("the second lacks %v after the move", lacks)
	}
}

// The second replica's events.bus fetches are stopped, so the quorum of i-1..i-3 is refused and
// events.bus_items_mv writes no row for it; the fetches then start. events.bus_items must hold
// the batch on both replicas, which only an insert of the same rows again writes.
func TestBusItemsHoldARefusedQuorumsBatchOnBothReplicas(t *testing.T) {
	s := newRig(t, "lag")
	c := s.cluster
	first, second := c.replica("first"), c.replica("second")
	second.stopFetches(fakeBus)
	batch := names("i", 1, 3)
	s.publishOnce(batch...)
	d := s.driver(lagTiming(), first, second)
	d.steps(1)
	inserts := c.inserts(fakeBus)
	requireRows(t, "the first round", inserts, len(batch))
	if inserts[0].Quorum != 2 || inserts[0].Code != 319 {
		t.Fatalf("the batch's quorum insert answered %+v, want Code 319 on a quorum of 2", inserts[0])
	}

	second.startFetches(fakeBus)
	d.mustUntil("a mark over i-3", 6, d.markedAt(3))

	for _, r := range []*fakeReplica{first, second} {
		if items := heldItems(r); !slices.Equal(items, batch) {
			t.Errorf("events.bus_items on %s holds %v, want %v", r.name, items, batch)
		}
	}
}

// Three replicas are active and two are listed. The second listed replica's events.bus fetches
// stop while the unlisted third fetches, so a quorum of the listed count would be met without the
// second. insert_quorum must be 3, and after the first is lost the second holds every row a mark
// claims.
func TestAnActiveUnlistedReplicaCountsInTheQuorum(t *testing.T) {
	s := newRig(t, "lag")
	c := s.cluster
	first, second := c.replica("first"), c.replica("second")
	c.unlistedReplica("third")
	s.publishOnce("v-1", "v-2")
	d := s.driver(lagTiming(), first, second)
	d.mustUntil("a mark over v-2", 4, d.markedAt(2))

	second.stopFetches(fakeBus)
	s.publishOnce("v-3", "v-4", "v-5")
	d.steps(3)
	for _, insert := range c.inserts("") {
		if insert.Quorum > 0 && insert.Settings.Get("insert_quorum") != "3" {
			t.Errorf("an insert into events.%s carried insert_quorum %q, want 3", insert.Table, insert.Settings.Get("insert_quorum"))
		}
	}

	first.down()
	claimed := uint64(0)
	for _, m := range second.marksFinal() {
		claimed = max(claimed, m.Through)
	}
	if claimed < s.seq("v-2") {
		t.Fatalf("the second's marks claim through %d, below v-2: the check below would test no row", claimed)
	}
	var lacks []string
	for _, raw := range names("v", 1, 5) {
		if s.seq(raw) <= claimed && second.raws()[raw] == 0 {
			lacks = append(lacks, raw)
		}
	}
	if len(lacks) > 0 {
		t.Errorf("a mark claims through %d, yet the second lacks %v", claimed, lacks)
	}
}

// The server profile sets materialized_views_ignore_errors to 1 and the second replica stops
// fetching events.bus_items: the writer's own setting must keep the quorum insert failing with
// Code 319, so rule 7 sends the batch again and the second holds its items itself.
func TestAViewErrorTheProfileWouldIgnoreStillFailsTheQuorum(t *testing.T) {
	s := newRig(t, "lag")
	c := s.cluster
	first, second := c.replica("first"), c.replica("second")
	c.setProfile("materialized_views_ignore_errors", "1")
	second.stopFetches(fakeItems)
	batch := names("v", 1, 3)
	s.publishOnce(batch...)
	d := s.driver(lagTiming(), first, second)
	d.steps(1)
	inserts := c.inserts(fakeBus)
	requireRows(t, "the first round", inserts, len(batch))

	if inserts[0].Quorum != 2 || inserts[0].Code != 319 {
		t.Errorf("the batch's quorum insert answered %+v, want Code 319", inserts[0])
	}
	if items := heldItems(second); !slices.Equal(items, batch) {
		t.Errorf("rule 7: events.bus_items on the second holds %v while its fetches stop, want %v", items, batch)
	}

	second.startFetches(fakeItems)
	d.mustUntil("a mark over v-3", 6, d.markedAt(3))
	for _, r := range []*fakeReplica{first, second} {
		if items := heldItems(r); !slices.Equal(items, batch) {
			t.Errorf("events.bus_items on %s holds %v, want %v", r.name, items, batch)
		}
	}
}

// A listed replica is down when the writer starts. The writer must start and store, its quorum
// failing with Code 285 because the down replica still counts, and append no mark until that
// replica answers.
func TestAListedReplicaDownAtStartHoldsBackEveryMark(t *testing.T) {
	s := newRig(t, "lag")
	c := s.cluster
	first, second := c.replica("first"), c.replica("second")
	second.down()
	batch := names("s", 1, 3)
	s.publishOnce(batch...)
	d := s.driver(lagTiming(), first, second)
	d.mustUntil("s-3 stored on the first", 4, holds(first, "s-3"))
	d.steps(2)

	refused := slices.ContainsFunc(c.inserts(fakeBus), func(insert fakeInsert) bool {
		return insert.Code == 285 && insert.Settings.Get("insert_quorum") == "2"
	})
	if !refused {
		t.Errorf("no events.bus insert was refused with Code 285 on a quorum of 2: %+v", c.inserts(fakeBus))
	}
	if marks := heldMarks(first); len(marks) > 0 {
		t.Errorf("marks %v landed while a listed replica was down", marks)
	}
	if missing := unheldOn(first, s.msgsOf(batch...)); len(missing) > 0 {
		t.Errorf("rule 7: the first does not hold %v", missing)
	}

	second.up()
	d.mustUntil("a mark over s-3 once the second answers", 6, d.markedAt(3))
	for _, r := range []*fakeReplica{first, second} {
		if missing := unheldOn(r, s.msgsOf(batch...)); len(missing) > 0 {
			t.Errorf("%s does not hold %v", r.name, missing)
		}
	}
}

// One replica is down for a spell of rounds. Every round must run without going back to setup,
// p's rounds and the tail storing every message under rule 7; with both replicas up, the
// control, the rounds mark as they go.
func TestAReplicaDownSendsNoRoundBackToSetup(t *testing.T) {
	for _, down := range []bool{true, false} {
		name := "one replica down"
		if !down {
			name = "both up"
		}
		t.Run(name, func(t *testing.T) {
			s := newRig(t, "lag")
			c := s.cluster
			first, second := c.replica("first"), c.replica("second")
			tm := lagTiming()
			tm.idleMark = time.Nanosecond
			s.publishOnce("c-1", "c-2")
			d := s.driver(tm, first, second)
			d.mustUntil("a mark over c-2", 4, d.markedAt(2))

			if down {
				second.down()
			}
			var published []string
			for i := range 5 {
				ours, tails := "p-"+strconv.Itoa(i), "t-"+strconv.Itoa(i)
				s.publishOnce(ours)
				if _, err := d.writer.round(d.r.ctx); err != nil {
					t.Fatalf("round %d went back to setup: %v", i, err)
				}
				s.publishOnce(tails)
				out, err := d.writer.tailRound(d.r.ctx)
				if err != nil {
					t.Fatalf("tail round %d failed: %v", i, err)
				}
				if down && (!out.ran || out.read == 0 || !holds(first, tails)()) {
					t.Fatalf("tail round %d did not store %s while a replica was down: %+v", i, tails, out)
				}
				published = append(published, ours, tails)
			}
			if _, err := d.writer.round(d.r.ctx); err != nil {
				t.Fatalf("the last round went back to setup: %v", err)
			}
			if missing := unheldOn(first, s.msgsOf(published...)); len(missing) > 0 {
				t.Errorf("the first does not hold %v", missing)
			}
			if !down {
				if v := d.writer.view(); v.newest == nil || v.newest.through != s.seq("t-4") {
					t.Errorf("with both replicas up the newest mark is %+v, want one over t-4", v.newest)
				}
			}
		})
	}
}

// system.replicas is refused on every address, as with the grant removed, while publishing goes
// on. Every message must be stored, under rule 7, and no mark may land until the grant is back;
// with the grant in place, the control, marks keep landing.
func TestARefusedReplicaReadStoresEverythingAndMarksNothing(t *testing.T) {
	for _, refused := range []bool{true, false} {
		name := "grant removed"
		if !refused {
			name = "grant in place"
		}
		t.Run(name, func(t *testing.T) {
			s := newRig(t, "lag")
			c := s.cluster
			first, second := c.replica("first"), c.replica("second")
			tm := lagTiming()
			tm.idleMark = time.Nanosecond
			s.publishOnce("g-1", "g-2")
			d := s.driver(tm, first, second)
			d.mustUntil("a mark over g-2", 4, d.markedAt(2))

			if refused {
				first.refuseReplicaRead()
				second.refuseReplicaRead()
			}
			marks := len(c.inserts(fakeMarks))
			var during []string
			for i := range 5 {
				raw := "during-" + strconv.Itoa(i)
				during = append(during, raw)
				s.publishOnce(raw)
				d.steps(1)
			}
			landed := len(c.inserts(fakeMarks)) - marks
			for _, r := range []*fakeReplica{first, second} {
				if missing := unheldOn(r, s.msgsOf(during...)); len(missing) > 0 {
					t.Errorf("%s does not hold %v", r.name, missing)
				}
			}
			if refused && landed > 0 {
				t.Errorf("%d marks were inserted while the replica read was refused: %v", landed, heldMarks(first))
			}
			if !refused && landed == 0 {
				t.Errorf("no mark was inserted with the grant in place")
			}

			if refused {
				first.allowReplicaRead()
				second.allowReplicaRead()
			}
			d.mustUntil("a mark over the last message", 6, d.markedAt(s.seq("during-4")))
		})
	}
}

// While replica B is down, rule 7 stores four batches on A alone. B returns unable to fetch any
// part that holds the oldest of them, three batches below the newest, so no canary of the newest
// mark names it. A is then lost and a new writer starts on B: every message is on B or in a gap
// there. B fetching every part is the control.
func TestNoMarkClaimsABatchTheSurvivorNeverFetched(t *testing.T) {
	for _, blocked := range []bool{true, false} {
		name := "one part blocked"
		if !blocked {
			name = "every part fetched"
		}
		t.Run(name, func(t *testing.T) {
			s := newRig(t, "lag")
			c := s.cluster
			a, b := c.replica("a"), c.replica("b")
			s.publishOnce("n-1", "n-2")
			d := s.driver(lagTiming(), a, b)
			d.mustUntil("a mark over n-2", 4, d.markedAt(2))

			b.down()
			var named []string
			for batch := 1; batch <= 4; batch++ {
				raws := names("batch"+strconv.Itoa(batch), 1, 3)
				named = append(named, raws...)
				s.publishOnce(raws...)
				d.steps(1)
			}
			if blocked {
				b.blockFetch(fakeBus, c.busBlocks("batch1-1")...)
			}
			b.up()
			d.steps(1)

			a.down()
			onB := s.driver(lagTiming(), b)
			s.publishOnce("after")
			onB.until(12, holds(b, "after"))

			if lacks := s.lacking(b, s.msgsOf(append(append([]string{"n-1", "n-2"}, named...), "after")...)); len(lacks) > 0 {
				t.Errorf("B lacks %v", lacks)
			}
		})
	}
}

// A replica roll: the second replica stops for a spell longer than R1's bound and starts again,
// with publishing throughout. Every message must be stored within the bound of its publish, and
// once the second answers, the marks resume and insert again with quorum what rule 7 stored. The
// spell is 1.5 s and the bound 1 s, as 90 s and 60 s in production.
func TestEveryMessageIsStoredInTimeThroughAReplicaRoll(t *testing.T) {
	const bound = time.Second
	s := newRig(t, "lag")
	c := s.cluster
	first, second := c.replica("first"), c.replica("second")
	clock := newStoreClock()
	s.publishOnce("roll-start")
	w := servedWriter(s, lagTiming(), clockedProxy(t, first, clock), clockedProxy(t, second, clock))
	waitUntil(t, "a mark over roll-start", 5*time.Second, func() bool {
		v := w.view()
		return v.newest != nil && v.newest.through == s.seq("roll-start")
	})

	second.down()
	published := publishPaced(s, "down", 30, 50*time.Millisecond)
	n := len(c.inserts(fakeBus))
	second.up()
	maps.Copy(published, publishPaced(s, "up", 10, 50*time.Millisecond))
	waitUntil(t, "a mark over the last message", 10*time.Second, func() bool {
		v := w.view()
		return v.newest != nil && v.newest.through == s.seq("up-9")
	})

	delays, unstored := clock.delays(published)
	if late := lateBeyond(delays, unstored, bound); len(late) > 0 {
		t.Errorf("stored later than %v after publish: %v", bound, late)
	}
	again := 0
	for _, insert := range busInsertsSince(c, n) {
		if insert.Quorum == 2 && insert.Code == 0 {
			again += insert.Rows
		}
	}
	if again < 30 {
		t.Errorf("once the second answered, quorum inserts carried %d rows, want the 30 the spell stored under rule 7 at least", again)
	}
	for _, r := range []*fakeReplica{first, second} {
		if missing := unheldOn(r, s.msgsOf(slices.Collect(maps.Keys(published))...)); len(missing) > 0 {
			t.Errorf("%s does not hold %v", r.name, missing)
		}
	}
}
