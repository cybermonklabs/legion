//go:build unix

package main

import (
	"context"
	"slices"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/testnats"
)

// lagCase drives the round-10 acceptance's cases on the fake replicas: the writer serves first,
// with second current, until stop makes second lag; after more messages, the writer moves to
// second, failing over ("failover") or as a new writer listing second first ("coldstart").
type lagCase struct {
	t              *testing.T
	ctx            context.Context
	url            string
	w              writer
	first, second  *fakeReplica
	deliver, cover func(payloads ...string)
}

func newLagCase(t *testing.T, id string) *lagCase {
	url := testnats.URL(t)
	nc := testnats.Connect(t, url)
	t.Cleanup(nc.Close)
	js, err := nc.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	notificationStream(t, js, id)
	cluster := newFakeCluster(t)
	c := &lagCase{t: t, ctx: context.Background(), url: url, first: cluster.replica("first"), second: cluster.replica("second")}
	c.w = stepWriter(t, js, url, c.first, c.second)
	if err := setUp(c.ctx, &c.w); err != nil {
		t.Fatal(err)
	}
	c.deliver = func(payloads ...string) {
		t.Helper()
		publishAll(t, js, "notifications.legion.p.state", payloads...)
		for range payloads {
			if err := c.w.insertAndAck(c.ctx, fetchOne(t, js)); err != nil {
				t.Fatal(err)
			}
		}
	}
	c.cover = func(...string) {
		t.Helper()
		if err := c.w.checkCoverage(c.ctx); err != nil {
			t.Fatal(err)
		}
	}
	return c
}

// move takes the writer to the second replica and runs setup and its read-back there.
func (c *lagCase) move(mode string) {
	c.t.Helper()
	switch mode {
	case "failover":
		c.first.set(true, false)
		if err := c.w.checkCoverage(c.ctx); err == nil {
			c.t.Fatal("the coverage check reached the replica that is down")
		}
	case "coldstart":
		c.w = stepWriter(c.t, c.w.js, c.url, c.second, c.first)
	}
	if err := setUp(c.ctx, &c.w); err != nil {
		c.t.Fatal(err)
	}
}

// Test 1. Both replicas hold a-1, a-2 and rows covering 2. The second replica then stops fetching
// events.bus ("bus"), or every table ("uniform", the control). The first stores b-3..b-5 and covers
// them; with "bus", the second gets the first replica's row covering 5 and still holds only a-1 and
// a-2, and its own row, whose SYNC cannot return, must stay at 2. The writer then moves to the
// second replica, which must hold b-3..b-5 or a gap over them.
func TestReplicaWhoseBusLagsItsCheckpointLendsNoCoverage(t *testing.T) {
	for _, v := range []struct{ lag, mode string }{{"bus", "failover"}, {"bus", "coldstart"}, {"uniform", "failover"}, {"uniform", "coldstart"}} {
		t.Run(v.lag+"/"+v.mode, func(t *testing.T) {
			c := newLagCase(t, "bus-lag")
			c.deliver("a-1", "a-2")
			c.cover()
			if got := c.second.own(); got.Covered != 2 {
				t.Fatalf("the second replica's own row %+v, want coverage 2 before it lags: the case judges nothing", got)
			}
			if v.lag == "bus" {
				c.second.stop(busTable)
			} else {
				c.second.stop()
			}
			c.deliver("b-3", "b-4", "b-5")
			c.cover()
			wantFirst := uint64(2)
			if v.lag == "bus" {
				wantFirst = 5
			}
			if peer, raws := c.second.coverage("first"), c.second.raws(); peer.Covered != wantFirst || len(raws) != 2 || c.w.covered != 5 {
				t.Fatalf("the second replica holds the first's row %+v and %v, the writer covers %d; want the first's row covering %d over a-1 and a-2, and 5: the case judges nothing", peer, raws, c.w.covered, wantFirst)
			}
			if own := c.second.own(); own.Covered != 2 {
				t.Errorf("the second replica's own row %+v vouches past a-2 while it lacks b-3..b-5", own)
			}
			c.move(v.mode)
			raws, gaps := c.second.raws(), c.second.gapList()
			for seq, payload := range map[uint64]string{3: "b-3", 4: "b-4", 5: "b-5"} {
				inGap := slices.ContainsFunc(gaps, func(g fakeGap) bool { return g.First <= seq && seq <= g.Last })
				if raws[payload] != 1 && !inGap {
					t.Fatalf("the second replica holds %v: %s missing behind coverage another key vouched for, in no gap; gaps %v, its rows %+v, writer coverage %d", raws, payload, gaps, c.second.allCoverage(), c.w.covered)
				}
			}
		})
	}
}

// Test 2. Both replicas hold a-1, a-2 and rows covering 2. x-3 and x-4 then leave the stream before
// the writer reads them, and the coverage check records the gap 3..4 on the first replica and covers
// 4. The second replica stops fetching events.gaps ("gaps"), or every table ("uniform"). After the
// move, the second replica must hold a gap over 3..4: spec R2 asks for a gap row where the stream
// dropped messages before the writer read them. Its own row's last_seen, 2, left the stream with
// them. After a failover the row is the one the running writer holds for that replica, so its
// coverage stands and the gap is exactly 3..4; a new writer holds none, so nothing shows the row
// predates no restore, its coverage is 0 and the gap starts at 1.
func TestReplicaWhoseGapsLagItsCheckpointKeepsTheGap(t *testing.T) {
	for _, v := range []struct{ lag, mode string }{{"gaps", "failover"}, {"gaps", "coldstart"}, {"uniform", "failover"}, {"uniform", "coldstart"}} {
		t.Run(v.lag+"/"+v.mode, func(t *testing.T) {
			c := newLagCase(t, "gaps-lag")
			c.deliver("a-1", "a-2")
			c.cover()
			if v.lag == "gaps" {
				c.second.stop(gapsTable)
			} else {
				c.second.stop()
			}
			publishAll(t, c.w.js, "notifications.legion.p.state", "x-3", "x-4")
			if err := c.w.js.PurgeStream(streamName); err != nil {
				t.Fatal(err)
			}
			c.cover()
			wantFirst := uint64(2)
			if v.lag == "gaps" {
				wantFirst = 4
			}
			if peer, gaps := c.second.coverage("first"), c.first.gapList(); peer.Covered != wantFirst || len(gaps) != 1 || gaps[0].First != 3 || gaps[0].Last != 4 || len(c.second.gapList()) != 0 {
				t.Fatalf("the second replica holds the first's row %+v and gaps %v, the first gaps %v; want the first's row covering %d, no gap, and 3..4: the case judges nothing", peer, c.second.gapList(), gaps, wantFirst)
			}
			c.move(v.mode)
			want := []fakeGap{{Stream: checkpointKey("gaps-lag"), First: 3, Last: 4, Reason: reasonExpired}}
			if v.mode == "coldstart" {
				want[0].First = 1
			}
			if gaps := c.second.gapList(); !slices.Equal(gaps, want) {
				t.Fatalf("gaps on the second replica %v, want %v; its rows %+v, writer coverage %d", gaps, want, c.second.allCoverage(), c.w.covered)
			}
		})
	}
}

// k-no-loss 03's order on the fakes: the first replica refuses bus inserts, so the batch of x-3 and
// x-4 fails there and the writer moves to the second replica, whose own row, written by this
// writer at the last coverage check, still covers and saw 2. The stream then drops everything
// through 4. The row the second replica holds is the one the writer holds for it, so it still
// vouches for a-1 and a-2: the gap must be exactly 3..4, not from 1 over the stored messages.
func TestFailoverOntoTheRowTheWriterHoldsKeepsItsCoverage(t *testing.T) {
	c := newLagCase(t, "held-row")
	c.deliver("a-1", "a-2")
	c.cover()
	c.first.set(false, true)
	publishAll(t, c.w.js, "notifications.legion.p.state", "x-3", "x-4")
	if err := c.w.insertAndAck(c.ctx, fetchOne(t, c.w.js)); err == nil {
		t.Fatal("the first replica took the refused insert")
	}
	if err := c.w.js.PurgeStream(streamName); err != nil {
		t.Fatal(err)
	}
	if own, held := c.second.own(), c.w.keys["second"]; c.w.clickhouse.serving() != "second" || own.Covered != 2 || own.LastSeen != 2 || held.Covered != 2 {
		t.Fatalf("the writer serves %q, the second replica's own row %+v, the row the writer holds for it %+v; want the second replica, 2/2 and coverage 2: the case judges nothing", c.w.clickhouse.serving(), own, held)
	}
	if err := setUp(c.ctx, &c.w); err != nil {
		t.Fatal(err)
	}
	c.cover()
	want := []fakeGap{{Stream: checkpointKey("held-row"), First: 3, Last: 4, Reason: reasonExpired}}
	if gaps := c.second.gapList(); !slices.Equal(gaps, want) {
		t.Fatalf("gaps on the second replica %v, want exactly %v: a-1 and a-2 stay covered; its rows %+v, writer coverage %d", gaps, want, c.second.allCoverage(), c.w.covered)
	}
	if raws := c.second.raws(); raws["a-1"] != 1 || raws["a-2"] != 1 {
		t.Fatalf("the second replica holds %v, want a-1 and a-2", raws)
	}
}

// Test 2 with the second replica's anchor still in the stream: x-3 and x-4 expire after the writer
// saw through y-6, and only sequences 1..4 leave the stream. The second replica's own row, seen
// through 6, still covers 2 when it stops fetching events.gaps ("gaps") or every table
// ("uniform"), so the move keeps that coverage and the gap is exactly 3..4. A writer that trusts no
// coverage (setup's coverage 0) writes 1..4 over stored messages instead.
func TestReplicaWhoseGapsLagKeepsTheExactGapWhileItsAnchorStays(t *testing.T) {
	for _, v := range []struct{ lag, mode string }{{"gaps", "failover"}, {"gaps", "coldstart"}, {"uniform", "failover"}, {"uniform", "coldstart"}} {
		t.Run(v.lag+"/"+v.mode, func(t *testing.T) {
			c := newLagCase(t, "gaps-anchor")
			c.deliver("a-1", "a-2")
			c.cover()
			publishAll(t, c.w.js, "notifications.legion.p.state", "x-3", "x-4", "y-5", "y-6")
			c.cover()
			if own := c.second.own(); own.Covered != 2 || own.LastSeen != 6 {
				t.Fatalf("the second replica's own row %+v, want 2 seen through 6: the case judges nothing", own)
			}
			if v.lag == "gaps" {
				c.second.stop(gapsTable)
			} else {
				c.second.stop()
			}
			if err := c.w.js.PurgeStream(streamName, &nats.StreamPurgeRequest{Sequence: 5}); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				if err := c.w.insertAndAck(c.ctx, fetchOne(t, c.w.js)); err != nil {
					t.Fatal(err)
				}
			}
			c.cover()
			if own, gaps := c.second.own(), c.first.gapList(); own.Covered != 2 || own.LastSeen != 6 || len(gaps) != 1 || gaps[0].First != 3 || gaps[0].Last != 4 || len(c.second.gapList()) != 0 {
				t.Fatalf("the second replica's own row %+v and gaps %v, the first's gaps %v; want 2 seen through 6, none, and 3..4: the case judges nothing", own, c.second.gapList(), gaps)
			}
			c.move(v.mode)
			want := []fakeGap{{Stream: checkpointKey("gaps-anchor"), First: 3, Last: 4, Reason: reasonExpired}}
			if gaps := c.second.gapList(); !slices.Equal(gaps, want) {
				t.Fatalf("gaps on the second replica %v, want exactly %v; its rows %+v, writer coverage %d", gaps, want, c.second.allCoverage(), c.w.covered)
			}
		})
	}
}
