//go:build unix

package main

import (
	"slices"
	"testing"
)

// setUpNoting runs setup, notes the read-back it started, and runs that read-back to its end, as
// the serve loop does between fetches. It returns nil when setup started none.
func (c *lagCase) setUpNoting() *readBackRange {
	c.t.Helper()
	if err := c.w.setup(c.ctx); err != nil {
		c.t.Fatal(err)
	}
	var started *readBackRange
	if c.w.readBack != nil {
		noted := *c.w.readBack
		started = &noted
	}
	for c.w.readBack != nil {
		if err := c.w.readBackStep(c.ctx); err != nil {
			c.t.Fatal(err)
		}
	}
	return started
}

// moveNoting takes the writer to the second replica as move does, and returns the read-back setup
// started there.
func (c *lagCase) moveNoting(mode string) *readBackRange {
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
	return c.setUpNoting()
}

// requireHeldOrInGap fails the test unless replica holds each payload, the message at sequence
// index+1, or a gap row over it.
func (c *lagCase) requireHeldOrInGap(replica *fakeReplica, payloads ...string) {
	c.t.Helper()
	raws, gaps := replica.raws(), replica.gapList()
	for i, payload := range payloads {
		seq := uint64(i + 1)
		inGap := slices.ContainsFunc(gaps, func(g fakeGap) bool { return g.First <= seq && seq <= g.Last })
		if raws[payload] != 1 && !inGap {
			c.t.Fatalf("the %s replica holds %v: %s (sequence %d) missing, in no gap; gaps %v, its rows %+v, writer coverage %d", replica.name, raws, payload, seq, gaps, replica.allCoverage(), c.w.covered)
		}
	}
}

// Test 17, a clone. Both replicas hold a-1..a-3 and rows covering 3; the second replica's own row
// records its highest bus block. A clone then drops the second replica's bus parts at or below that
// block, and the window stays open: its bus fetches are stopped and a new writer lists it first
// ("stopped/coldstart"), or the replica holding the parts is down and the writer fails over
// ("down/failover"). The row vouches for parts the replica no longer holds, so setup must take
// coverage 0 and read back, and the second replica must end holding a-1..a-3 or a gap over them.
func TestCloneAtTheOwnRowsBlockReadsBack(t *testing.T) {
	for _, v := range []struct{ window, mode string }{{"stopped", "coldstart"}, {"down", "failover"}} {
		t.Run(v.window+"/"+v.mode, func(t *testing.T) {
			c := newLagCase(t, "clone")
			c.deliver("a-1", "a-2", "a-3")
			c.cover()
			own := c.second.own()
			if own.Covered != 3 || own.BusBlock == 0 || len(c.second.raws()) != 3 {
				t.Fatalf("the second replica's own row %+v over %v, want coverage 3 and a bus block over a-1..a-3: the case judges nothing", own, c.second.raws())
			}
			if v.window == "stopped" {
				c.second.stop(busTable)
			} else {
				c.first.set(true, false)
			}
			c.second.clone(busTable, 0, own.BusBlock)
			if raws := c.second.raws(); len(raws) != 0 {
				t.Fatalf("the second replica holds %v after the clone, want none of a-1..a-3: the case judges nothing", raws)
			}
			started := c.moveNoting(v.mode)
			if started == nil || started.from != 1 {
				t.Errorf("setup on the cloned replica started the read-back %+v, want one from 1: coverage 0 under its own row %+v", started, own)
			}
			c.requireHeldOrInGap(c.second, "a-1", "a-2", "a-3")
		})
	}
}

// Test 17, newer parts only. Both replicas hold a-1..a-3 and rows covering 3. The second replica
// then stops fetching events.bus, and the first stores b-4 and b-5 with no coverage check between,
// so the second is still to fetch only parts above its own row's block, as a replica that restarted
// behind the others is. The writer then moves there: the first replica down ("failover"), or a new
// writer listing the second first ("coldstart"). Its SYNC times out, but the row stands: no gap, and
// a read-back of b-4 and b-5 alone, the messages since the last coverage check.
func TestReplicaWithOnlyNewerPartsToFetchKeepsItsCoverage(t *testing.T) {
	for _, mode := range []string{"failover", "coldstart"} {
		t.Run(mode, func(t *testing.T) {
			c := newLagCase(t, "newer-parts")
			c.deliver("a-1", "a-2", "a-3")
			c.cover()
			own := c.second.own()
			c.second.stop(busTable)
			c.deliver("b-4", "b-5")
			if raws := c.second.raws(); own.Covered != 3 || own.BusBlock == 0 || len(raws) != 3 || len(c.first.raws()) != 5 {
				t.Fatalf("the second replica's own row %+v over %v, the first holds %v; want coverage 3 over a-1..a-3 alone, and five messages: the case judges nothing", own, raws, c.first.raws())
			}
			inserted := c.second.insertedRows()
			started := c.moveNoting(mode)
			if started == nil || started.from != 4 || started.through != 5 {
				t.Errorf("setup on the second replica started the read-back %+v, want 4..5: its own row %+v stands", started, own)
			}
			if raws, n := c.second.raws(), c.second.insertedRows()-inserted; len(raws) != 5 || n > 2 {
				t.Fatalf("the second replica holds %v after %d rows read back, want all five after at most b-4 and b-5", raws, n)
			}
			if gaps := c.second.gapList(); len(gaps) != 0 {
				t.Fatalf("gaps on the second replica %v, want none: it lost no message", gaps)
			}
		})
	}
}

// Test 17, batches stored after the check. An earlier coverage check covers a-1 and a later one
// a-2, its own row recording bus block B; b-3..b-5 are then stored in three batches with coverage
// unchanged. Those rows read no blocks, so each must keep B. A clone then drops the first replica's
// bus parts above the earlier check's block, through B: a-2's, with a-1's oldest part kept, so a
// row that recorded 0 would let the clone pass. The first replica's bus fetches are stopped while
// the second holds the parts, and a new writer starts on the first: it must take coverage 0 and
// read back a-2.
func TestCloneUnderRowsThatKeptTheCheckedBlockReadsBack(t *testing.T) {
	c := newLagCase(t, "kept-block")
	c.deliver("a-1")
	c.cover()
	earlier := c.first.own()
	c.deliver("a-2")
	c.cover()
	checked := c.first.own()
	c.deliver("b-3", "b-4", "b-5")
	newest := c.first.own()
	if earlier.Covered != 1 || checked.Covered != 2 || earlier.BusBlock >= checked.BusBlock || newest.At <= checked.At || newest.Covered != 2 || newest.LastSeen != 5 {
		t.Fatalf("the first replica's own rows %+v, %+v, then %+v; want coverage 1, then 2 at a higher bus block, then a newer row of 2 that saw 5: the case judges nothing", earlier, checked, newest)
	}
	if newest.BusBlock != checked.BusBlock {
		t.Errorf("the newest own row records bus block %d, want %d, the block the coverage check read: a row that raises no coverage keeps its key's blocks", newest.BusBlock, checked.BusBlock)
	}
	c.first.stop(busTable)
	c.first.clone(busTable, earlier.BusBlock, checked.BusBlock)
	if raws := c.first.raws(); len(raws) != 4 || raws["a-2"] != 0 || len(c.second.raws()) != 5 {
		t.Fatalf("the first replica holds %v and the second %v after the clone, want every message but a-2, and all five: the case judges nothing", raws, c.second.raws())
	}
	c.w = stepWriter(t, c.w.js, c.url, c.first, c.second)
	started := c.setUpNoting()
	if started == nil || started.from != 1 {
		t.Errorf("setup on the cloned replica started the read-back %+v, want one from 1: coverage 0 under its own row %+v", started, newest)
	}
	c.requireHeldOrInGap(c.first, "a-1", "a-2", "b-3", "b-4", "b-5")
}

// Test 17, a read-only replica. Both replicas hold a-1..a-3 and rows covering 3. A clone then drops
// the first replica's bus parts at or below its own row's block, and the first replica answers both
// SYNCs with Code 242 (TABLE_IS_READ_ONLY), as a replica does while it clones: its queue then
// shows nothing of what it lost. A new writer that starts on it must fail setup and write no row.
func TestReadOnlyReplicaFailsSetupWritingNothing(t *testing.T) {
	c := newLagCase(t, "read-only")
	c.deliver("a-1", "a-2", "a-3")
	c.cover()
	own := c.first.own()
	if own.Covered != 3 || own.BusBlock == 0 {
		t.Fatalf("the first replica's own row %+v, want coverage 3 and a bus block: the case judges nothing", own)
	}
	c.first.stop(busTable)
	c.first.clone(busTable, 0, own.BusBlock)
	c.first.clearQueue()
	c.first.refuseSync(242)
	if raws := c.first.raws(); len(raws) != 0 {
		t.Fatalf("the first replica holds %v after the clone, want none of a-1..a-3: the case judges nothing", raws)
	}
	firstRows, secondRows := c.first.allCoverage(), c.second.allCoverage()
	firstGaps, secondGaps := c.first.gapList(), c.second.gapList()
	firstInserted, secondInserted := c.first.insertedRows(), c.second.insertedRows()
	c.w = stepWriter(t, c.w.js, c.url, c.first, c.second)
	if err := c.w.setup(c.ctx); exceptionCode(err) != 242 {
		t.Fatalf("setup on the read-only replica returned %v with coverage %d and the read-back %+v, want its SYNC's Code 242: only a SYNC that timed out shows the replica's queue", err, c.w.covered, c.w.readBack)
	}
	if rows := c.first.allCoverage(); !slices.Equal(rows, firstRows) {
		t.Fatalf("the first replica's coverage rows %+v after the failed setup, want %+v", rows, firstRows)
	}
	if rows := c.second.allCoverage(); !slices.Equal(rows, secondRows) {
		t.Fatalf("the second replica's coverage rows %+v after the failed setup, want %+v", rows, secondRows)
	}
	if first, second := c.first.gapList(), c.second.gapList(); !slices.Equal(first, firstGaps) || !slices.Equal(second, secondGaps) {
		t.Fatalf("gaps %v and %v after the failed setup, want %v and %v", first, second, firstGaps, secondGaps)
	}
	if first, second := c.first.insertedRows(), c.second.insertedRows(); first != firstInserted || second != secondInserted {
		t.Fatalf("bus rows inserted %d and %d after the failed setup, want %d and %d", first, second, firstInserted, secondInserted)
	}
}
