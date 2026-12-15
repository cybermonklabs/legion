//go:build unix

package main

import (
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/testnats"
)

// deliverBatch publishes payloads and has the writer insert and acknowledge them as one delivered
// batch, so they reach the store as one part. A fetch can return fewer messages than are stored
// while the durable's pending count trails the stream, so it fetches until it holds them all.
func (c *lagCase) deliverBatch(payloads ...string) {
	c.t.Helper()
	publishAll(c.t, c.w.js, "notifications.legion.p.state", payloads...)
	sub, err := c.w.js.PullSubscribe("", "", nats.Bind(streamName, "event-store"))
	if err != nil {
		c.t.Fatal(err)
	}
	defer func() { _ = sub.Unsubscribe() }()
	var msgs []*nats.Msg
	deadline := time.Now().Add(15 * time.Second)
	for len(msgs) < len(payloads) {
		if time.Now().After(deadline) {
			c.t.Fatalf("fetched %d of the %d messages %v", len(msgs), len(payloads), payloads)
		}
		batch, err := sub.Fetch(len(payloads)-len(msgs), nats.MaxWait(5*time.Second))
		if err != nil && !errors.Is(err, nats.ErrTimeout) {
			c.t.Fatal(err)
		}
		msgs = append(msgs, batch...)
	}
	if err := c.w.insertAndAck(c.ctx, msgs); err != nil {
		c.t.Fatal(err)
	}
}

// busBlock is the block of the bus part of r that holds payload.
func busBlock(t *testing.T, r *fakeReplica, payload string) uint64 {
	t.Helper()
	defer r.view()()
	for block, part := range r.parts[busTable] {
		if slices.ContainsFunc(part.bus, func(row fakeBusRow) bool { return row.Raw == payload }) {
			return block
		}
	}
	t.Fatalf("no bus part of the %s replica holds %s", r.name, payload)
	return 0
}

// pendingBus is the bus blocks r's system.replication_queue lists as parts to fetch.
func pendingBus(r *fakeReplica) []uint64 {
	defer r.lock()()
	return r.lacking(busTable)
}

// newestRow is the coverage row r holds with the newest at, of any key.
func newestRow(r *fakeReplica) fakeCoverage {
	var newest fakeCoverage
	for _, row := range r.allCoverage() {
		if row.At > newest.At {
			newest = row
		}
	}
	return newest
}

// Test 3, within-table order. A replica whose replication queue fails an entry can fetch a later
// part of a table before an earlier one, and so hold the bus message at the newest row's coverage
// while it lacks messages below it. Both replicas hold a-1, a-2 and rows covering 2. P1 (b-3..b-5)
// and then P2 (c-6) go to the first replica as one part each; the second fetches both, stops
// fetching events.bus and loses P1 to a clone, which lists it as a part to fetch. The coverage
// check then covers 6 on the first replica, and that row reaches the second as its newest; the
// second's own row must stay at 2, since its SYNC of events.bus cannot return. The writer then
// moves to the second replica: the first down ("failover"), or a new writer listing the second
// first ("coldstart"). The stream still holds P1, so the second must end holding it.
func TestReplicaHoldingALaterPartWithoutAnEarlierOneLendsNoCoverage(t *testing.T) {
	for _, mode := range []string{"failover", "coldstart"} {
		t.Run(mode, func(t *testing.T) {
			c := newLagCase(t, "part-order")
			c.deliver("a-1", "a-2")
			c.cover()
			c.deliverBatch("b-3", "b-4", "b-5")
			c.deliver("c-6")
			p1 := busBlock(t, c.first, "b-3")
			if raws := c.second.raws(); len(raws) != 6 || busBlock(t, c.first, "b-5") != p1 || busBlock(t, c.first, "c-6") <= p1 {
				t.Fatalf("the second replica holds %v, P1 is bus block %d; want all six messages, with b-3..b-5 in one part below c-6's: the case judges nothing", raws, p1)
			}
			c.second.stop(busTable)
			c.second.clone(busTable, p1, p1+1)
			c.cover()
			newest, raws := newestRow(c.second), c.second.raws()
			if newest.Covered != 6 || c.second.coverage("first").Covered != 6 || c.w.covered != 6 || raws["c-6"] != 1 || raws["b-3"]+raws["b-4"]+raws["b-5"] != 0 || !slices.Contains(pendingBus(c.second), p1) {
				t.Fatalf("the second replica's newest row %+v, the first's row there %+v, it holds %v and is to fetch bus blocks %v, the writer covers %d; want the first's row covering 6 there, newest at 6, c-6 without b-3..b-5, block %d pending, and 6: the case judges nothing", newest, c.second.coverage("first"), raws, pendingBus(c.second), c.w.covered, p1)
			}
			if own := c.second.own(); own.Covered != 2 {
				t.Errorf("the second replica's own row %+v, want coverage 2: its SYNC of events.bus could not return while P1 was to fetch, so nothing proved it holds b-3..b-5", own)
			}
			c.move(mode)
			raws = c.second.raws()
			for _, payload := range []string{"b-3", "b-4", "b-5"} {
				if raws[payload] != 1 {
					t.Fatalf("the second replica holds %v after the move: %s of P1 missing behind the newest row's coverage; gaps %v, its rows %+v, writer coverage %d", raws, payload, c.second.gapList(), c.second.allCoverage(), c.w.covered)
				}
			}
		})
	}
}

// Test 6, precision. Both replicas hold a-1..a-4 and rows covering 4, then b-5..b-7, which no
// coverage check covered yet, and the writer moves to the second: the first down ("failover"), or a
// new writer listing the second first ("coldstart"). Every row there is true of the second, so the
// move must write no gap and read back no more than the messages since the last coverage check. A
// rule that trusted no coverage would read the stream back from 1 on every move.
func TestMoveBetweenCurrentReplicasReadsBackOneInterval(t *testing.T) {
	for _, mode := range []string{"failover", "coldstart"} {
		t.Run(mode, func(t *testing.T) {
			c := newLagCase(t, "precision")
			c.deliver("a-1", "a-2", "a-3", "a-4")
			c.cover()
			c.deliver("b-5", "b-6", "b-7")
			raws, own, inserted := c.second.raws(), c.second.own(), c.second.insertedRows()
			if len(raws) != 7 || own.Covered != 4 || c.w.covered != 4 || inserted != 0 {
				t.Fatalf("the second replica holds %v with its own row %+v after %d rows inserted through it, the writer covers %d; want all seven, coverage 4, none and 4: the case judges nothing", raws, own, inserted, c.w.covered)
			}
			c.move(mode)
			if n := c.second.insertedRows(); n > 3 {
				t.Fatalf("the move read back %d messages into the second replica, want at most b-5..b-7, the 3 since the last coverage check: its own row %+v covered 4", n, own)
			}
			for _, r := range []*fakeReplica{c.first, c.second} {
				if gaps := r.gapList(); len(gaps) != 0 {
					t.Fatalf("gaps on the %s replica %v, want none: no message was lost", r.name, gaps)
				}
			}
			if raws := c.second.raws(); len(raws) != 7 {
				t.Fatalf("the second replica holds %v after the move, want all seven", raws)
			}
		})
	}
}

// Test 13, no stall. The coverage check writes the other replica's row after the serving replica's
// own row, through the serving replica, so there the newest row is the other replica's. The rollback
// check must compare the own row with the own row the writer last wrote: compared with the newest at
// of any key, every write after the first peer row would look rolled back, and the writer would
// acknowledge nothing more. The writer serves the first replica through three coverage checks, and
// stores and acknowledges a message before each and after the last.
func TestPeerRowNewerThanTheOwnRowStallsNothing(t *testing.T) {
	c := newLagCase(t, "no-stall")
	for check := 0; check <= 3; check++ {
		payload := fmt.Sprintf("m-%d", check+1)
		publishAll(t, c.w.js, "notifications.legion.p.state", payload)
		if err := c.w.insertAndAck(c.ctx, fetchOne(t, c.w.js)); err != nil {
			t.Fatalf("after %d coverage checks the writer did not store and acknowledge %s: %v; the first replica's own row %+v, the second's %+v", check, payload, err, c.first.own(), c.first.coverage("second"))
		}
		if !settled(c.w.js) || c.first.raws()[payload] != 1 {
			t.Fatalf("after %d coverage checks the first replica holds %v and the durable settled=%t, want %s stored and acknowledged", check, c.first.raws(), settled(c.w.js), payload)
		}
		if check == 3 {
			break
		}
		c.cover()
		own, peer := c.first.own(), c.first.coverage("second")
		if peer.Covered != uint64(check+1) || peer.At <= own.At || c.w.keys["first"].AtMillis >= c.w.lastAt.UnixMilli() {
			t.Fatalf("check %d: on the first replica its own row %+v and the second's %+v, the writer's own row at %d and newest at %s; want the second's row covering %d written after the own row: the case judges nothing", check+1, own, peer, c.w.keys["first"].AtMillis, c.w.lastAt, check+1)
		}
	}
}

// Test 15, the reset. Both replicas hold a-1..a-3 and rows covering 3. The writer then sees x-4 and
// x-5 and stores neither, and the stream is restored, under its id, to a snapshot taken at 3 and
// receives new-4. The writer records the restore on the first replica, the gap 4..5, and in the same
// insert lowers the second replica's row. With the second current ("current") that row takes the
// lowered coverage and the restored stream's last_seen. With the second's events.gaps fetches
// stopped ("gaps") it lacks the gap, so its row must keep last_seen 5 and x-5's timestamp: a writer
// that then fails over to it finds the restore again from that row and writes a gap over 4..5 there.
// A row that took last_seen 4 there would hide the restore, and x-4 and x-5 would be lost unrecorded.
func TestResetLowersTheOtherReplicasRow(t *testing.T) {
	for _, lag := range []string{"current", "gaps"} {
		t.Run(lag, func(t *testing.T) {
			c := newLagCase(t, "reset")
			nc := testnats.Connect(t, c.url)
			t.Cleanup(nc.Close)
			c.deliver("a-1", "a-2", "a-3")
			c.cover()
			snapshot := snapshotStream(t, nc)
			publishAll(t, c.w.js, "notifications.legion.p.state", "x-4", "x-5")
			c.cover()
			seen, err := c.w.js.GetMsg(streamName, 5)
			if err != nil {
				t.Fatal(err)
			}
			if peer, raws := c.second.own(), c.first.raws(); c.w.covered != 3 || c.w.lastSeen != 5 || peer.Covered != 3 || peer.LastSeen != 5 || len(raws) != 3 {
				t.Fatalf("the writer covers %d and saw %d, the second replica's row %+v, the first holds %v; want 3, 5, the same, and a-1..a-3 alone: the case judges nothing", c.w.covered, c.w.lastSeen, peer, raws)
			}
			if lag == "gaps" {
				c.second.stop(gapsTable)
			}
			restoreStream(t, nc, c.w.js, snapshot)
			publishAll(t, c.w.js, "notifications.legion.p.state", "new-4")
			restored, err := c.w.js.GetMsg(streamName, 4)
			if err != nil {
				t.Fatal(err)
			}
			if err := c.w.checkCoverage(c.ctx); !errors.Is(err, errStreamReset) {
				t.Fatalf("coverage check after the restore = %v, want %v", err, errStreamReset)
			}
			if err := setUp(c.ctx, &c.w); err != nil {
				t.Fatal(err)
			}
			wantGap := fakeGap{Stream: checkpointKey("reset"), First: 4, Last: 5, Reason: reasonRestored}
			if gaps := c.first.gapList(); !slices.Equal(gaps, []fakeGap{wantGap}) || c.w.covered != 0 || c.w.lastSeen != 4 {
				t.Fatalf("gaps on the first replica %v, the writer covers %d and saw %d; want %v, 0 and 4: the case judges nothing", gaps, c.w.covered, c.w.lastSeen, wantGap)
			}
			peer := c.second.coverage("second")
			if lag == "current" {
				if want := restored.Time.UTC().Format(publishedLayout); peer.Covered != 0 || peer.LastSeen != 4 || peer.LastSeenAt != want {
					t.Fatalf("the second replica's row after the reset %+v, want coverage 0 and last_seen 4 at %s, the restored stream's", peer, want)
				}
				return
			}
			if want := seen.Time.UTC().Format(publishedLayout); peer.Covered != 0 || peer.LastSeen != 5 || peer.LastSeenAt != want {
				t.Errorf("the second replica's row after the reset %+v, want coverage 0 and last_seen 5 at %s, x-5's: it lacks the gap row, so its row must still show the restore", peer, want)
			}
			if gaps := c.second.gapList(); len(gaps) != 0 {
				t.Fatalf("gaps on the second replica %v, want none before the move: the case judges nothing", gaps)
			}
			c.move("failover")
			gaps := c.second.gapList()
			if !slices.ContainsFunc(gaps, func(g fakeGap) bool { return g.First <= 4 && g.Last >= 5 }) {
				t.Fatalf("gaps on the second replica after the failover %v, want one over 4..5, which the writer saw and stored nowhere; its rows %+v", gaps, c.second.allCoverage())
			}
		})
	}
}

// The other replica's row follows the proof. Both replicas hold a-1 and rows covering 1. With the
// second replica's events.bus fetches stopped, its SYNC of events.bus cannot return, so its row must
// stay at 1 across two coverage checks that raise the first's. Once its fetches start again, the
// next coverage check's SYNC returns and its row must reach the first's.
func TestPeerRowAdvancesOnlyOnceItsSyncReturns(t *testing.T) {
	c := newLagCase(t, "peer-proof")
	c.deliver("a-1")
	c.cover()
	if peer := c.second.own(); peer.Covered != 1 {
		t.Fatalf("the second replica's own row %+v, want coverage 1 before it stops fetching: the case judges nothing", peer)
	}
	c.second.stop(busTable)
	for check := 1; check <= 2; check++ {
		c.deliver(fmt.Sprintf("b-%d", check+1))
		c.cover()
		if own := c.first.own(); own.Covered != uint64(check+1) {
			t.Fatalf("check %d: the first replica's own row %+v, want coverage %d: the case judges nothing", check, own, check+1)
		}
		if peer := c.second.own(); peer.Covered != 1 {
			t.Fatalf("check %d: the second replica's own row %+v while it fetches no bus part, want coverage 1: nothing proved it holds b-2..b-%d (it holds %v)", check, peer, check+1, c.second.raws())
		}
	}
	c.second.start(busTable)
	c.cover()
	if peer := c.second.own(); peer.Covered != 3 {
		t.Fatalf("the second replica's own row %+v one coverage check after its fetches started, want coverage 3", peer)
	}
}
