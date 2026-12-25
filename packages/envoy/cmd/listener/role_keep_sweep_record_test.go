package main

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestARestartedListenersSweepStartsFromTheStateTheLastPassRecorded(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	keepEnded(t, harness.client, "sweep-record-ended-1", 0)
	const heldRole = "sweep-record-held"
	held := keepUnended(t, harness.client, heldRole)
	keepEnded(t, harness.client, "sweep-record-ended-2", 0)
	walked := func() int64 {
		t.Helper()
		return counterValue(t, metricsBody(t, harness), sweepWalkedSeries)
	}

	first := newKeptRoleSweep()
	sweepAgain(t, harness.config, first)
	if got := walked(); got != 1 {
		t.Fatalf("%s is %d after the first listener's pass, want 1: with no recorded state the pass reads each lane from its cursor, and only role %s's lane holds a copy past it", sweepWalkedSeries, got, heldRole)
	}
	if first.from != held {
		t.Fatalf("the first listener's sweep holds from %d, want %d, role %s's copy", first.from, held, heldRole)
	}
	restarted := newKeptRoleSweep()
	sweepAgain(t, harness.config, restarted)
	if got := walked(); got != 1 {
		t.Fatalf("%s is %d after a restarted listener's first pass, want still 1: that pass takes role %s's copy from the recorded state and reads only what the stream stored since the first pass read through", sweepWalkedSeries, got, heldRole)
	}
	if restarted.from != held || restarted.through < first.through {
		t.Fatalf("the restarted listener's sweep holds from %d and read through %d, want %d, role %s's copy, and at least %d, where the first listener's pass read through", restarted.from, restarted.through, held, heldRole, first.through)
	}
}

// TestAnUnusableRecordFallsBackToSeeding writes a record that names a lane's copy by sequence,
// then runs a first pass with a read budget too small to read any lane's head: a pass that adopts
// the record holds the copy by sequence, and a pass that seeds holds the lane unseen with no copy
// named. The control row's record is usable and must be adopted; a record of another stream, one
// whose ThroughAt is not the store time at its Through, one whose Through is past the stream's
// end, and one of another form must each be refused, so the pass seeds.
func TestAnUnusableRecordFallsBackToSeeding(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		adopted bool
		spoil   func(*bus.KeptSweepStart)
		version int
	}{
		{name: "control: a usable record", adopted: true},
		{name: "a record of another stream", spoil: func(s *bus.KeptSweepStart) { s.Stream += "-other" }},
		{name: "a ThroughAt that is not the store time at Through", spoil: func(s *bus.KeptSweepStart) { s.ThroughAt = s.ThroughAt.Add(time.Second) }},
		{name: "a Through past the stream's end", spoil: func(s *bus.KeptSweepStart) { s.Through += 1000 }},
		{name: "a record of another form", version: bus.KeptSweepVersion - 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			harness := newListenerDeliveryHarness(t)
			cfg := harness.config
			cfg.keptPassReadsMax = 1
			ctx := testwait.Context(t)
			const role = "sweep-unusable-record"
			held := keepUnended(t, harness.client, role)
			stream, err := harness.client.StreamID(ctx)
			if err != nil {
				t.Fatal(err)
			}
			stored, err := harness.client.StoredMessageAt(ctx, held)
			if err != nil {
				t.Fatal(err)
			}
			start := bus.KeptSweepStart{Stream: stream, Through: held, ThroughAt: stored.Time, Held: []bus.KeptSweepLane{{
				Subject: bus.KeptRoleSubject(role),
				Copies:  []bus.KeptSweepCopy{{Seq: held, Stored: stored.Time, Window: roleKeepWindow}},
			}}}
			if row.spoil != nil {
				row.spoil(&start)
			}
			if row.version != 0 {
				start.Version = row.version
				data, err := json.Marshal(start)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := harness.client.JS().Publish(bus.KeptSweepSubject, data, natsgo.Context(ctx)); err != nil {
					t.Fatalf("write the record of form %d: %v", row.version, err)
				}
			} else if err := harness.client.PublishKeptSweepStart(ctx, start); err != nil {
				t.Fatalf("write the record: %v", err)
			}

			sweep := newKeptRoleSweep()
			sweepAgain(t, cfg, sweep)
			named := slices.ContainsFunc(sweep.held.lanes[role][0], func(c walkedKeptCopy) bool { return c.seq == held })
			open := sweep.held.open[keptLane{role: role}]
			t.Logf("after the pass the sweep names %v of role %s's lane and holds the stretch %+v", sweep.held.lanes[role][0], role, open)
			if row.adopted && !named {
				t.Fatalf("the pass did not hold role %s's copy at %d by sequence, want the usable record adopted", role, held)
			}
			if !row.adopted && (named || !open.unseen) {
				t.Fatalf("the pass holds role %s's copy at %d by sequence (%v) and its stretch %+v, want the record refused and the lane held unseen", role, held, named, open)
			}
		})
	}
}

// keptPrefixRead is a read of the kept prefix by its wildcard filter, the sweep's walk, that the
// server received: the sequence it starts at, and when the tap saw it.
type keptPrefixRead struct {
	start uint64
	at    time.Time
}

// storedReadTap records every stored-message read of bus.Stream the server receives.
type storedReadTap struct {
	conn    *natsgo.Conn
	sub     *natsgo.Subscription
	mu      sync.Mutex
	handled int64
	prefix  []keptPrefixRead
}

func tapStoredReads(t *testing.T, url string) *storedReadTap {
	t.Helper()
	tap := &storedReadTap{conn: testnats.Connect(t, url)}
	t.Cleanup(tap.conn.Close)
	sub, err := tap.conn.Subscribe("$JS.API.STREAM.MSG.GET."+bus.Stream, func(msg *natsgo.Msg) {
		var request struct {
			Seq  uint64 `json:"seq"`
			Next string `json:"next_by_subj"`
		}
		decoded := json.Unmarshal(msg.Data, &request) == nil
		tap.mu.Lock()
		defer tap.mu.Unlock()
		tap.handled++
		if decoded && request.Next == bus.KeptTopicPrefix+">" {
			tap.prefix = append(tap.prefix, keptPrefixRead{start: request.Seq, at: time.Now()})
		}
	})
	if err != nil {
		t.Fatalf("watch the stored-message reads: %v", err)
	}
	tap.sub = sub
	if err := tap.conn.Flush(); err != nil {
		t.Fatalf("flush the watch of the stored-message reads: %v", err)
	}
	return tap
}

// settled answers how many stored-message reads the server received before the call, and the
// reads of the kept prefix among them, in the order it received them. The server queues a read to
// the tap before it answers it, and the tap's flush answers after every message queued before it.
func (tap *storedReadTap) settled(t *testing.T) (int64, []keptPrefixRead) {
	t.Helper()
	if err := tap.conn.Flush(); err != nil {
		t.Fatalf("flush the watch of the stored-message reads: %v", err)
	}
	testwait.Until(t, "the tap to record every stored-message read the server sent it", func() (string, bool) {
		pending, _, pendingErr := tap.sub.Pending()
		delivered, deliveredErr := tap.sub.Delivered()
		tap.mu.Lock()
		handled := tap.handled
		tap.mu.Unlock()
		return fmt.Sprintf("%d pending, %d delivered, %d recorded (%v, %v)", pending, delivered, handled, pendingErr, deliveredErr),
			pendingErr == nil && deliveredErr == nil && pending == 0 && delivered == handled
	})
	tap.mu.Lock()
	defer tap.mu.Unlock()
	return tap.handled, slices.Clone(tap.prefix)
}

// TestAnAdoptedRecordBelowTheFloorListsTheLanesAndDoesNotWalkFromItsThrough writes a record whose
// Through is a copy no drain ended, naming that copy, then stores an ended lane and a message on
// no kept lane. With a read floor one second back, set two seconds after the kept messages, the
// record's Through lies below the floor: a listener's first pass adopts the record, and the server
// must receive no read of the kept prefix by its wildcard filter that starts below the floor; the
// pass logs the skipped walk and still holds the record's copy by sequence. The control row keeps
// the default floor, below Through: the same pass walks from Through+1, and the server receives
// that read, so the tap sees a walk.
func TestAnAdoptedRecordBelowTheFloorListsTheLanesAndDoesNotWalkFromItsThrough(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		below bool
	}{
		{name: "control: the record's Through lies above the floor"},
		{name: "the record's Through lies below the floor", below: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			url := testnats.URL(t)
			harness := newListenerDeliveryHarnessOn(t, setupPublishTestClientOn(t, url))
			cfg, client := harness.config, harness.client
			ctx := testwait.Context(t)
			const role = "sweep-record-below-floor"
			stuck := keepUnended(t, client, role)
			stream, err := client.StreamID(ctx)
			if err != nil {
				t.Fatal(err)
			}
			stored, err := client.StoredMessageAt(ctx, stuck)
			if err != nil {
				t.Fatal(err)
			}
			if err := client.PublishKeptSweepStart(ctx, bus.KeptSweepStart{Stream: stream, Through: stuck, ThroughAt: stored.Time, Held: []bus.KeptSweepLane{{
				Subject: bus.KeptRoleSubject(role),
				Copies:  []bus.KeptSweepCopy{{Seq: stuck, Stored: stored.Time, Window: roleKeepWindow}},
			}}}); err != nil {
				t.Fatalf("write the record: %v", err)
			}
			keepEnded(t, client, "sweep-record-below-floor-ended", 0)
			if row.below {
				time.Sleep(2 * time.Second)
				cfg.keptFloorAge = time.Second
			}
			if _, err := client.JS().Publish(sweepBlockFiller, []byte("{}"), natsgo.Context(ctx)); err != nil {
				t.Fatalf("store a message past the kept messages: %v", err)
			}

			tap := tapStoredReads(t, url)
			sweep := newKeptRoleSweep()
			sweepAgain(t, cfg, sweep)
			reads, walk := tap.settled(t)
			started := linesIn(harness.logs.String(), "listener kept role sweep pass started", nil)
			t.Logf("record Through %d; the server received %d stored-message reads, of the kept prefix %+v; pass started %v", stuck, reads, walk, started)
			if reads == 0 {
				t.Fatalf("UNKNOWN: the server tap saw no stored-message read during the pass, so it cannot tell whether the pass walked")
			}
			if len(started) != 1 {
				t.Fatalf("the pass logged %d lines that it started, want 1", len(started))
			}
			floorRead, _ := started[0]["floor"].(float64)
			floor := uint64(floorRead)
			skipped := started[0]["skipped_walk_below_floor"] == true
			if !slices.ContainsFunc(sweep.held.lanes[role][0], func(c walkedKeptCopy) bool { return c.seq == stuck }) {
				t.Errorf("after the pass the sweep names %v of role %s's lane, want the record's copy at %d held by sequence", sweep.held.lanes[role][0], role, stuck)
			}
			if !row.below {
				if !slices.ContainsFunc(walk, func(r keptPrefixRead) bool { return r.start == stuck+1 }) || skipped {
					t.Fatalf("with the floor at %d the server received reads of the kept prefix from %+v and the pass logged skipped=%v, want a read from %d, the adopted record's Through+1, and no skipped walk", floor, walk, skipped, stuck+1)
				}
				return
			}
			if floor <= stuck+1 {
				t.Fatalf("the pass's floor is %d, want it past %d, the record's Through+1", floor, stuck+1)
			}
			var below []uint64
			for _, read := range walk {
				if read.start < floor {
					below = append(below, read.start)
				}
			}
			if len(below) != 0 || !skipped {
				t.Fatalf("the server received reads of the kept prefix from %v, below the floor %d, and the pass logged skipped=%v; want no such read and the skipped walk logged", below, floor, skipped)
			}
		})
	}
}

// TestALaneWhoseStuckCopyLiesBelowTheFloorGetsOneGivenUpNotice keeps one copy no drain ended on a
// lane, then, two seconds later, a message on no kept lane, and runs two passes with a read floor
// one second back from the stream's newest message. The lane's copy lies below the floor, which no
// read by subject starts before, so the passes must give the lane up in exactly one notice naming
// a stretch that holds the copy, and count one on the floor's counter. The control row's floor
// lies four hours back: the copy is above it, and no notice is written.
func TestALaneWhoseStuckCopyLiesBelowTheFloorGetsOneGivenUpNotice(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		below bool
	}{
		{name: "control: the stuck copy lies above the floor"},
		{name: "the stuck copy lies below the floor", below: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			harness := newListenerDeliveryHarness(t)
			cfg := harness.config
			ctx := testwait.Context(t)
			const role = "sweep-floor-given-up"
			stuck := keepUnended(t, harness.client, role)
			if row.below {
				time.Sleep(2 * time.Second)
				cfg.keptFloorAge = time.Second
			}
			if _, err := harness.client.JS().Publish(sweepBlockFiller, []byte("{}"), natsgo.Context(ctx)); err != nil {
				t.Fatalf("store a message past the copy: %v", err)
			}
			gaveUp := func() int64 {
				t.Helper()
				return max(counterValue(t, metricsBody(t, harness), "test_role_kept_sweep_floor_gave_up"), 0)
			}
			before := gaveUp()
			sweep := newKeptRoleSweep()
			sweepAgain(t, cfg, sweep)
			sweepAgain(t, cfg, sweep)
			stored, err := readStored(ctx, harness.client, bus.KeptGivenUpSubject(role))
			if err != nil {
				t.Fatalf("read role %s's given-up notices: %v", role, err)
			}
			var notices []bus.KeptLaneGivenUp
			for _, msg := range stored {
				var notice bus.KeptLaneGivenUp
				if err := json.Unmarshal(msg.Data, &notice); err != nil {
					t.Fatalf("decode the notice at %d: %v", msg.Sequence, err)
				}
				notices = append(notices, notice)
			}
			counted := gaveUp() - before
			t.Logf("role %s's copy at %d; given-up notices %+v; the floor's counter moved by %d", role, stuck, notices, counted)
			if !row.below {
				if len(notices) != 0 || counted != 0 {
					t.Fatalf("with the copy above the floor the passes wrote %+v and counted %d, want no notice and no count", notices, counted)
				}
				return
			}
			if len(notices) != 1 || counted != 1 {
				t.Fatalf("the passes wrote %d given-up notices (%+v) and counted %d, want one of each", len(notices), notices, counted)
			}
			if n := notices[0]; n.Role != role || n.From > stuck || n.Through < stuck || n.Floor <= stuck || n.FloorAt == 0 {
				t.Fatalf("the notice is %+v, want role %s, a stretch that holds the copy at %d, and a floor past it with its store time", n, role, stuck)
			}
		})
	}
}

// TestAGivenUpStretchTheSweepProvesHoldsNoCopyWritesNoNotice ends a role's copy, lets a pass with
// no record list the lanes and read the role's head, then removes the copy and the filler after it
// from the stream, as age removes them, so a drain from the lane's cursor starts below the stream's
// first sequence and gives the lane up to a read floor a few messages back from the stream's end
// (bytes). The sweep's coverage began below the cursor, and past it the stretch holds filler and
// another role's copy, which the pass's listing, or a second pass's walk, covered, and no copy of the
// role: the drain moves the cursor to below the floor with no notice and no count. One control row
// keeps a copy of the role after the passes, inside the stretch, where no pass read; the other
// removes the messages before the first pass, so the sweep's coverage begins past the cursor. In
// both the drain stores one notice whose stretch starts one past the cursor, and moves the cursor
// past it naming that notice. Each drain then reads the role's newest copy, which waits, and moves
// the cursor to below it.
func TestAGivenUpStretchTheSweepProvesHoldsNoCopyWritesNoNotice(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name        string
		walked      bool
		copied      bool
		purgedFirst bool
	}{
		{name: "the pass's listing names no copy of the role in the stretch"},
		{name: "the second pass's walk names no copy of the role in the stretch", walked: true},
		{name: "control: a copy no pass read lies in the stretch", copied: true},
		{name: "control: the stream removed the stretch's start before the sweep's coverage began", purgedFirst: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			harness := newListenerDeliveryHarness(t)
			cfg, client, ctx := harness.config, harness.client, testwait.Context(t)
			const role = "given-up-proven-empty"
			filler := make([]byte, 2000)
			fill := func(n int) {
				t.Helper()
				for range n {
					if _, err := client.JS().Publish(sweepBlockFiller, filler, natsgo.Context(ctx)); err != nil {
						t.Fatalf("store a filler message: %v", err)
					}
				}
			}
			purge := func(below uint64) {
				t.Helper()
				if err := client.JS().PurgeStream(bus.Stream, &natsgo.StreamPurgeRequest{Sequence: below}); err != nil {
					t.Fatalf("remove the messages below %d from the stream, as age removes them: %v", below, err)
				}
			}
			ended := keepUnended(t, client, role)
			fill(1)
			cursorAt := writeCursor(t, client, role, bus.KeptRoleCursor{Kept: ended}, 0)
			if row.purgedFirst {
				purge(cursorAt)
			}
			fill(20)
			keepEnded(t, client, role+"-other", 0)
			sweep := newKeptRoleSweep()
			sweepAgain(t, cfg, sweep)
			listed := sweep.through
			if !row.purgedFirst {
				purge(cursorAt)
			}
			if row.walked {
				fill(20)
				keepEnded(t, client, role+"-other-later", 0)
				sweepAgain(t, cfg, sweep)
			}
			var copied uint64
			if row.copied {
				copied = keepUnended(t, client, role)
				fill(20)
			}
			newest := keepUnended(t, client, role)
			drain := cfg
			drain.keptFloorBytes = 16_000
			floor, _, _, err := client.ReadFloor(ctx, drain.keptReadFloorAge(), drain.keptReadBytesBound())
			if err != nil {
				t.Fatalf("read the drain's read floor: %v", err)
			}
			t.Logf("role %s's ended copy at %d left the stream below its cursor at %d; the listing read through %d, the passes through %d; the copy no pass read is at %d, the newest at %d; the drain's floor is %d",
				role, ended, cursorAt, listed, sweep.through, copied, newest, floor)
			switch {
			case floor <= cursorAt || newest < floor:
				t.Fatalf("UNKNOWN: the floor %d is not past the stream's first sequence %d and at or below the newest copy %d, so the stretch holds no stored message or holds the newest copy", floor, cursorAt, newest)
			case !row.copied && floor-1 > sweep.through:
				t.Fatalf("UNKNOWN: the stretch ends at %d, past %d, where the passes read through", floor-1, sweep.through)
			case row.walked && floor-1 <= listed:
				t.Fatalf("UNKNOWN: the stretch ends at %d, within what the first pass's listing read (through %d), so the walk proves nothing of it", floor-1, listed)
			case row.copied && (copied >= floor || copied <= sweep.through):
				t.Fatalf("UNKNOWN: the copy at %d lies outside the stretch past what the passes read, %d through %d", copied, sweep.through+1, floor-1)
			}

			gaveUp := func() int64 {
				t.Helper()
				return max(counterValue(t, metricsBody(t, harness), "test_role_kept_sweep_floor_gave_up"), 0)
			}
			before := gaveUp()
			if err := drainKeptRole(ctx, drain, role, drain.now); err != nil {
				t.Fatalf("drain role %s: %v", role, err)
			}
			notices := givenUpNotices(t, client, role)
			counted := gaveUp() - before
			writes, err := readStored(ctx, client, bus.KeptRoleCursorSubject(role))
			if err != nil {
				t.Fatalf("read role %s's cursor writes: %v", role, err)
			}
			var cursors []bus.KeptRoleCursor
			for _, msg := range writes {
				var cursor bus.KeptRoleCursor
				if err := json.Unmarshal(msg.Data, &cursor); err != nil {
					t.Fatalf("decode the cursor write at %d: %v", msg.Sequence, err)
				}
				cursors = append(cursors, cursor)
			}
			atFloor := slices.IndexFunc(cursors, func(c bus.KeptRoleCursor) bool { return c.Kept == floor-1 })
			passed := linesIn(harness.logs.String(), keptProvenEmptyLine, map[string]any{"role": role})
			t.Logf("given-up notices %+v; the floor's counter moved by %d; the cursor writes %+v; lines %v", notices, counted, cursors, passed)
			if atFloor < 0 || cursors[len(cursors)-1].Kept != newest-1 {
				t.Fatalf("the cursor writes are %+v, want one at %d, one below the floor, and the last at %d, below the newest copy, which waits", cursors, floor-1, newest-1)
			}
			if row.copied || row.purgedFirst {
				if len(notices) != 1 || counted != 1 || len(passed) != 0 {
					t.Fatalf("the drain wrote %d notices (%+v), counted %d and logged %d passes with no notice, want one notice, one count and no such line: no evidence covers the stretch from %d (the copy no pass read is at %d)", len(notices), notices, counted, len(passed), ended+1, copied)
				}
				if n := notices[0]; n.From != ended+1 || n.Through != floor-1 || cursors[atFloor].GivenUp != n.MsgID() {
					t.Fatalf("the notice is %+v and the cursor write at its end %+v, want the stretch %d through %d named by that write", n, cursors[atFloor], ended+1, floor-1)
				}
				return
			}
			if len(notices) != 0 || counted != 0 {
				t.Fatalf("the drain wrote %+v and counted %d, want no notice and no count: the sweep proves the stretch %d through %d holds no copy of role %s", notices, counted, ended+1, floor-1, role)
			}
			if cursors[atFloor].GivenUp != "" {
				t.Fatalf("the cursor write at %d is %+v, want it naming no notice", floor-1, cursors[atFloor])
			}
			if len(passed) != 1 || passed[0]["from"] != float64(ended+1) || passed[0]["through"] != float64(floor-1) {
				t.Fatalf("the drain logged %v, want one line naming the stretch %d through %d", passed, ended+1, floor-1)
			}
		})
	}
}

func givenUpNotices(t *testing.T, client *bus.Client, role string) []bus.KeptLaneGivenUp {
	t.Helper()
	stored, err := readStored(testwait.Context(t), client, bus.KeptGivenUpSubject(role))
	if err != nil {
		t.Fatalf("read role %s's given-up notices: %v", role, err)
	}
	var notices []bus.KeptLaneGivenUp
	for _, msg := range stored {
		var notice bus.KeptLaneGivenUp
		if err := json.Unmarshal(msg.Data, &notice); err != nil {
			t.Fatalf("decode the notice at %d: %v", msg.Sequence, err)
		}
		notices = append(notices, notice)
	}
	return notices
}

// TestAWaitingCopyOverWalksWithAMovingFloorGetsAtMostOneNotice keeps one copy on a role's lane
// after 30 filler messages and drains the lane three times with no holder, so the copy waits,
// under a read floor set by bytes that lies below the copy and moves up one filler message, and
// what the drain before stored, before each later drain. The first drain gives the lane up from
// its cursor to below the floor in one notice and then reads the copy from the floor; the later
// drains must store no notice, whether no sweep state serves them or a seeding pass left the lane
// unseen. The control row's first drain reads a copy from the stream's first sequence and waits at
// it, and the floor then moves past the copy: the next drain stores one notice whose stretch holds
// it.
func TestAWaitingCopyOverWalksWithAMovingFloorGetsAtMostOneNotice(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		unseen  bool
		control bool
	}{
		{name: "no sweep state serves the drains"},
		{name: "a seeding pass left the lane unseen", unseen: true},
		{name: "control: the floor moves past the copy the first drain waited at", control: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			harness := newListenerDeliveryHarness(t)
			cfg, client, ctx := harness.config, harness.client, testwait.Context(t)
			const role = "given-up-waiting-copy"
			filler := make([]byte, 2000)
			fill := func(n int) {
				t.Helper()
				for range n {
					if _, err := client.JS().Publish(sweepBlockFiller, filler, natsgo.Context(ctx)); err != nil {
						t.Fatalf("store a filler message: %v", err)
					}
				}
			}
			drain := cfg
			drain.keptFloorBytes = 40_000
			walk := func() uint64 {
				t.Helper()
				// A drain reuses a floor for keptFloorReuse, and these drains run seconds apart.
				drain.keptIndex.keepFloor("", keptFloor{}, time.Time{})
				floor, _, _, err := client.ReadFloor(ctx, drain.keptReadFloorAge(), drain.keptReadBytesBound())
				if err != nil {
					t.Fatalf("read the drain's read floor: %v", err)
				}
				if err := drainKeptRole(ctx, drain, role, drain.now); err != nil {
					t.Fatalf("drain role %s: %v", role, err)
				}
				return floor
			}
			if row.control {
				fill(2)
				waiting := keepUnended(t, client, role)
				fill(2)
				first := walk()
				fill(30)
				passed := walk()
				notices := givenUpNotices(t, client, role)
				t.Logf("role %s's copy at %d; the first drain's floor %d, the second's %d; given-up notices %+v", role, waiting, first, passed, notices)
				if first != 1 || passed <= waiting {
					t.Fatalf("UNKNOWN: the first floor %d is not the stream's first sequence, or the second %d is not past the copy at %d", first, passed, waiting)
				}
				if len(notices) != 1 || notices[0].From > waiting || notices[0].Through < waiting {
					t.Fatalf("the drains stored %+v, want one notice whose stretch holds the copy at %d", notices, waiting)
				}
				return
			}
			fill(30)
			waiting := keepUnended(t, client, role)
			if row.unseen {
				seed := cfg
				seed.keptPassReadsMax = 1
				sweepAgain(t, seed, newKeptRoleSweep())
				if view := cfg.keptIndex.view(keptLane{role: role}); !view.ready || !view.open.unseen {
					t.Fatalf("UNKNOWN: after the seeding pass the sweep holds role %s's lane as %+v, want it unseen", role, view)
				}
			}
			var floors []uint64
			for i := range 3 {
				if i != 0 {
					fill(1)
				}
				floors = append(floors, walk())
			}
			notices := givenUpNotices(t, client, role)
			cursor, err := client.ReadKeptRoleCursorAt(ctx, role, bus.KeptRoleCursorSubject(role))
			if err != nil {
				t.Fatalf("read role %s's cursor: %v", role, err)
			}
			t.Logf("role %s's copy at %d; the drains' floors %v; given-up notices %+v; the cursor %+v", role, waiting, floors, notices, cursor.Cursor)
			if floors[0] <= 1 || floors[0] >= floors[1] || floors[1] >= floors[2] || floors[2] > waiting {
				t.Fatalf("UNKNOWN: the floors %v do not rise from past the stream's first sequence to at most the copy at %d", floors, waiting)
			}
			if len(notices) != 1 || notices[0].From != 1 || notices[0].Through != floors[0]-1 || cursor.Cursor.Kept != waiting-1 {
				t.Fatalf("the drains stored %+v and left the cursor %+v, want one notice, of 1 through %d below the first drain's floor, and the cursor at %d, below the copy that waits", notices, cursor.Cursor, floors[0]-1, waiting-1)
			}
		})
	}
}

// TestACopyThatLeftTheStreamUnendedGetsAGivenUpNotice keeps a copy on a role's lane, writes the
// lane's cursor short of it (the control row's cursor passes it), and runs a pass, which names the
// copy and leaves it waiting for a holder. The stream then removes every message below the cursor,
// as age removes them, a second pass runs, and a second copy is kept above the read floor, so a
// drain reads the lane and moves its cursor past the first copy's sequence. The copy that left
// unended must lie in a given-up notice; the control row's stretch held only a copy its cursor had
// passed, and is given up with no notice.
func TestACopyThatLeftTheStreamUnendedGetsAGivenUpNotice(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		unended bool
	}{
		{name: "control: the cursor passed the copy before it left"},
		{name: "the copy left the stream unended", unended: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			harness := newListenerDeliveryHarness(t)
			cfg, client, ctx := harness.config, harness.client, testwait.Context(t)
			const role = "given-up-left-unended"
			fill := func(n int) {
				t.Helper()
				for range n {
					if _, err := client.JS().Publish(sweepBlockFiller, []byte("{}"), natsgo.Context(ctx)); err != nil {
						t.Fatalf("store a filler message: %v", err)
					}
				}
			}
			gone := keepUnended(t, client, role)
			fill(1)
			passed := gone
			if row.unended {
				passed = 0
			}
			cursorAt := writeCursor(t, client, role, bus.KeptRoleCursor{Kept: passed}, 0)
			fill(3)
			keepEnded(t, client, role+"-other", 0)
			sweep := newKeptRoleSweep()
			sweepAgain(t, cfg, sweep)
			named := slices.ContainsFunc(sweep.held.lanes[role][0], func(c walkedKeptCopy) bool { return c.seq == gone })
			if named != row.unended {
				t.Fatalf("UNKNOWN: after the first pass the sweep names role %s's copy at %d: %t, want %t", role, gone, named, row.unended)
			}
			if err := client.JS().PurgeStream(bus.Stream, &natsgo.StreamPurgeRequest{Sequence: cursorAt}, natsgo.Context(ctx)); err != nil {
				t.Fatalf("remove the messages below %d from the stream, as age removes them: %v", cursorAt, err)
			}
			sweepAgain(t, cfg, sweep)
			newest := keepUnended(t, client, role)
			if err := drainKeptRole(ctx, cfg, role, cfg.now); err != nil {
				t.Fatalf("drain role %s: %v", role, err)
			}
			notices := givenUpNotices(t, client, role)
			cursor, err := client.ReadKeptRoleCursorAt(ctx, role, bus.KeptRoleCursorSubject(role))
			if err != nil {
				t.Fatalf("read role %s's cursor: %v", role, err)
			}
			t.Logf("role %s's copy at %d, its cursor written at %d, the newest copy at %d; given-up notices %+v; the cursor %+v", role, gone, cursorAt, newest, notices, cursor.Cursor)
			if cursor.Cursor.Kept < gone {
				t.Fatalf("UNKNOWN: the drain left the cursor at %d, short of the copy at %d, so nothing passed it", cursor.Cursor.Kept, gone)
			}
			covered := slices.ContainsFunc(notices, func(n bus.KeptLaneGivenUp) bool { return n.From <= gone && gone <= n.Through })
			if row.unended && (len(notices) != 1 || !covered) {
				t.Fatalf("the drain moved the cursor past the copy at %d, which left the stream unended, and stored %+v, want one given-up notice covering it", gone, notices)
			}
			if !row.unended && len(notices) != 0 {
				t.Fatalf("the drain stored %+v, want none: the stretch it passed held only the copy at %d, which the cursor had passed", notices, gone)
			}
		})
	}
}

// TestALaneLeftWithOnlyALostCopyIsGivenUpByTheNextPass keeps a copy on a role's lane and writes
// the lane's cursor short of it (the control row's cursor passes it), runs a pass that names the
// copy, removes every message below the cursor, as age removes them, and runs a second pass, which
// still names the copy, since the cursor has not passed it. The lane then holds no copy, and none is
// kept after it. That pass, or the next, with the drain it hands the lane to, must give the copy up
// in a notice that covers it; the control row's lane holds nothing the cursor has not passed, so the
// last pass hands it to no drain: no notice, and no cursor write.
func TestALaneLeftWithOnlyALostCopyIsGivenUpByTheNextPass(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		unended bool
	}{
		{name: "control: the cursor passed the copy before it left"},
		{name: "the copy left the stream unended", unended: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			harness := newListenerDeliveryHarness(t)
			cfg, client, ctx := harness.config, harness.client, testwait.Context(t)
			const role = "given-up-lost-only"
			fill := func(n int) {
				t.Helper()
				for range n {
					if _, err := client.JS().Publish(sweepBlockFiller, []byte("{}"), natsgo.Context(ctx)); err != nil {
						t.Fatalf("store a filler message: %v", err)
					}
				}
			}
			gone := keepUnended(t, client, role)
			fill(1)
			passed := gone
			if row.unended {
				passed = 0
			}
			cursorAt := writeCursor(t, client, role, bus.KeptRoleCursor{Kept: passed}, 0)
			fill(3)
			keepEnded(t, client, role+"-other", 0)
			sweep := newKeptRoleSweep()
			sweepAgain(t, cfg, sweep)
			if err := client.JS().PurgeStream(bus.Stream, &natsgo.StreamPurgeRequest{Sequence: cursorAt}, natsgo.Context(ctx)); err != nil {
				t.Fatalf("remove the messages below %d from the stream, as age removes them: %v", cursorAt, err)
			}
			sweepAgain(t, cfg, sweep)
			before, err := client.ReadKeptRoleCursorAt(ctx, role, bus.KeptRoleCursorSubject(role))
			if err != nil {
				t.Fatalf("read role %s's cursor: %v", role, err)
			}
			named := slices.ContainsFunc(sweep.held.lanes[role][0], func(c walkedKeptCopy) bool { return c.seq == gone })
			if named != row.unended {
				t.Fatalf("UNKNOWN: after the second pass the sweep names role %s's copy at %d: %t, want %t", role, gone, named, row.unended)
			}
			if copies, err := readStored(ctx, client, bus.KeptRoleSubject(role)); err != nil || len(copies) != 0 {
				t.Fatalf("UNKNOWN: role %s's lane holds %d copies (%v), want none, so no copy can wake a drain", role, len(copies), err)
			}
			sweepAgain(t, cfg, sweep)
			notices := givenUpNotices(t, client, role)
			after, err := client.ReadKeptRoleCursorAt(ctx, role, bus.KeptRoleCursorSubject(role))
			if err != nil {
				t.Fatalf("read role %s's cursor: %v", role, err)
			}
			t.Logf("role %s's copy at %d, its cursor written at %d; after the second pass the sweep names it: %t, and the cursor is %+v at %d; after the third, notices %+v and the cursor %+v at %d",
				role, gone, cursorAt, named, before.Cursor, before.Sequence, notices, after.Cursor, after.Sequence)
			if !row.unended {
				if len(notices) != 0 || after.Sequence != before.Sequence {
					t.Fatalf("the third pass stored %+v and moved the cursor from %d to %d, want no notice and no cursor write: the lane holds nothing its cursor has not passed", notices, before.Sequence, after.Sequence)
				}
				return
			}
			if len(notices) != 1 || notices[0].From > gone || notices[0].Through < gone || after.Cursor.Kept < gone {
				t.Fatalf("one pass after the copy at %d left the stream unended, the drains stored %+v and left the cursor %+v, want one notice covering it and the cursor past it", gone, notices, after.Cursor)
			}
		})
	}
}

func TestACopyLeftUnendedForLongerThanAFirstWalkWindowStillGetsItsExpiryNotice(t *testing.T) {
	t.Parallel()
	rig := newHourRig(t)
	const role = "sweep-stuck-copy"
	stuck := rig.keep(role, outboxCopy(role, "", "a copy no pass ended before the listener started"))
	time.Sleep(1500 * time.Millisecond)
	later := rig.keep(role, outboxCopy(role, "", "a copy kept after it"))
	rig.moveClock(roleKeepWindow + time.Minute)

	sweepAgain(t, rig.listeners[0].cfg, newKeptRoleSweep())
	rig.waitPassed(role, later.sequence)
	notices := rig.expiryNotices(role)
	if !slices.ContainsFunc(notices, func(n storedNotice) bool { return n.notice.Sequence == stuck.sequence }) {
		t.Fatalf("role %s's expiry notices are %+v once its cursor passed %d, want one for the copy at %d that its keep left unended: a new listener's walk passed it", role, notices, later.sequence, stuck.sequence)
	}
	if !slices.ContainsFunc(notices, func(n storedNotice) bool { return n.notice.Sequence == later.sequence }) {
		t.Fatalf("role %s's expiry notices are %+v, want one for the copy at %d", role, notices, later.sequence)
	}
}

// TestAFirstPassWithNoRecordEndsAStuckCopyAndReadsNoBlockBetweenItAndTheStreamsEnd stores an
// ended lane in the stream's first block, 27 MB of filler, then two stuck copies, one Dispatch's
// and one a session's, in the last block. It closes the filler's blocks and runs the first pass of
// a listener with no recorded state. A read that walks the kept prefix from the first block fails
// on the first closed block, or answers no message there (the control), so a pass that reads the
// kept prefix from the stream's start never reaches the stuck copies, and the pass ends them only
// when no read it makes walks the stream from its start.
func TestAFirstPassWithNoRecordEndsAStuckCopyAndReadsNoBlockBetweenItAndTheStreamsEnd(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a 0000 file")
	}
	server, url := testnats.Start(t)
	rig := newHourRigOn(t, url)
	client := rig.client()
	const (
		role   = "sweep-no-record-stuck"
		sender = "ses_sweep_no_record_sender"
	)
	before := keepEnded(t, client, "sweep-no-record-ended-before", 0)
	filler := make([]byte, 900_000)
	for range 30 {
		if _, err := client.JS().Publish(sweepBlockFiller, filler, natsgo.Context(rig.ctx)); err != nil {
			t.Fatalf("store a filler message: %v", err)
		}
	}
	stuckNotice := rig.keep(role, outboxCopy(role, "", "Dispatch's copy no drain ended before any pass recorded its state"))
	stuckLetter := rig.keep(role, listenerCopy(role, sender, "a session's copy no drain ended before any pass recorded its state"))
	keepEnded(t, client, "sweep-no-record-ended-after", 0)

	blocks := streamBlocks(t, server)
	if len(blocks) < 4 {
		t.Fatalf("the stream holds %d blocks, want at least 4: the ended lane's block, two filler blocks and the block the stuck copies went to", len(blocks))
	}
	server.Stop(t)
	closeBlocks(t, blocks[1:len(blocks)-1])
	server.Start(t)
	testwait.Until(t, "the listener's client to reconnect", func() (string, bool) {
		return client.Connection().Status().String(), client.Connected()
	})

	t.Run("control: the stuck copies read at their sequences, and a read of the kept prefix from past the first block's kept messages does not reach them", func(t *testing.T) {
		ctx := testwait.Context(t)
		for _, held := range []laneCopy{stuckNotice, stuckLetter} {
			if stored, err := client.StoredMessageAt(ctx, held.sequence); err != nil || stored.Sequence != held.sequence {
				t.Fatalf("read the stuck copy at %d: %+v, %v; want it, from the last block, which is not closed", held.sequence, stored, err)
			}
		}
		if stored, err := client.NextStoredMessage(ctx, bus.KeptTopicPrefix+">", before+1); err == nil {
			t.Fatalf("the read of %s> from %d answered %d, want it to fail on a closed block or answer no message there", bus.KeptTopicPrefix, before+1, stored.Sequence)
		}
	})

	rig.moveClock(roleKeepWindow + time.Minute)
	sweepAgain(t, rig.listeners[0].cfg, rig.listeners[0].sweep)
	rig.waitDeadLetter(stuckLetter)
	rig.waitPassed(role, stuckLetter.sequence)
	if notices := rig.expiryNotices(role); !slices.ContainsFunc(notices, func(n storedNotice) bool { return n.notice.Sequence == stuckNotice.sequence }) {
		t.Fatalf("role %s's expiry notices are %+v, want one for Dispatch's stuck copy at %d", role, notices, stuckNotice.sequence)
	}
	if lines := linesIn(rig.listeners[0].harness.logs.String(), "listener kept role sweep could not read the kept copies", nil); len(lines) != 0 {
		t.Fatalf("the first pass logged %v, want every read it made to answer", lines)
	}
}

// TestAFirstPassWithNoRecordReadsNoBlockBetweenALanesAcknowledgedCopyAndItsStuckCopy keeps a
// copy on a lane in the stream's first block, with the lane's cursor past it, then 27 MB of
// filler, closes the filler's blocks, and keeps a copy no drain ended on the same lane more than
// the read floor's age later. A read of the lane by subject from past the acknowledged copy walks
// the closed blocks and fails (the control), so a first pass with no record ends the stuck copy
// only when no read it or its drain makes starts before the floor. In the second row no read
// decodes the lane's cursor at the first pass, so the pass names the lane's copies from the
// stretch's start; the cursor reads at the second pass. In the third row the floor is the byte
// bound, about two messages of the stream's mean size, under the default age: the pass's own
// record lands after the stuck copy, and the drain reads the floor afresh before it gives up.
func TestAFirstPassWithNoRecordReadsNoBlockBetweenALanesAcknowledgedCopyAndItsStuckCopy(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a 0000 file")
	}
	const floorAge = time.Second
	for _, row := range []struct {
		name        string
		undecodable bool
		floorBytes  uint64
	}{
		{name: "the lane's cursor reads"},
		{name: "no read decodes the lane's cursor at the first pass", undecodable: true},
		{name: "the byte bound sets the floor", floorBytes: 2_000_000},
	} {
		t.Run(row.name, func(t *testing.T) {
			server, url := testnats.Start(t)
			rig := newHourRigOn(t, url)
			client := rig.client()
			ctx := testwait.Context(t)
			const (
				role   = "sweep-floor-stuck"
				sender = "ses_sweep_floor_sender"
			)
			lane := keptLane{role: role}
			acked := keepUnended(t, client, role)
			var cursorAt uint64
			if row.undecodable {
				seq, err := client.PublishCursorAt(ctx, lane.cursorSubject(), []byte("{"), 0)
				if err != nil {
					t.Fatalf("write role %s's cursor no read can decode: %v", role, err)
				}
				cursorAt = seq
			} else {
				cursorAt = writeCursor(t, client, role, bus.KeptRoleCursor{Kept: acked}, 0)
			}
			filler := make([]byte, 900_000)
			for range 30 {
				if _, err := client.JS().Publish(sweepBlockFiller, filler, natsgo.Context(ctx)); err != nil {
					t.Fatalf("store a filler message: %v", err)
				}
			}
			blocks := streamBlocks(t, server)
			if len(blocks) < 3 {
				t.Fatalf("the stream holds %d blocks, want at least 3: the acknowledged copy's block, a filler block and the last block", len(blocks))
			}
			server.Stop(t)
			closeBlocks(t, blocks[1:len(blocks)-1])
			server.Start(t)
			testwait.Until(t, "the listener's client to reconnect", func() (string, bool) {
				return client.Connection().Status().String(), client.Connected()
			})
			time.Sleep(floorAge + time.Second)
			stuck := rig.keep(role, listenerCopy(role, sender, "a copy no drain ended, kept long after the lane's acknowledged copy"))

			if stored, err := client.NextStoredMessage(ctx, lane.subject(), acked+1); err == nil {
				t.Fatalf("control: the read of role %s's lane from %d answered %d, want it to fail on a closed block", role, acked+1, stored.Sequence)
			}

			cfg := rig.listeners[0].cfg
			cfg.keptFloorAge = floorAge
			if row.floorBytes != 0 {
				cfg.keptFloorAge, cfg.keptFloorBytes = 0, row.floorBytes
			}
			rig.moveClock(roleKeepWindow + time.Minute)
			sweep := newKeptRoleSweep()
			sweepAgain(t, cfg, sweep)
			if row.undecodable {
				writeCursor(t, client, role, bus.KeptRoleCursor{Kept: acked}, cursorAt)
				sweepAgain(t, cfg, sweep)
			}
			rig.waitDeadLetter(stuck)
		})
	}
}

// TestALaneOverTheScanBoundEndsEachCopyInOrder seeds a lane holding two stuck copies with a scan
// bound of one, so the sweep names the first copy and keeps the rest of the lane open. A drain
// that read the open stretch first would start past the named copy and pass it unended.
func TestALaneOverTheScanBoundEndsEachCopyInOrder(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		cold bool
	}{
		{name: "the drain reads the pass's index"},
		{name: "the drain of another listener reads the record", cold: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newHourRig(t)
			role := "sweep-over-bound"
			if row.cold {
				role += "-cold"
			}
			lane := keptLane{role: role}
			first := rig.keep(role, outboxCopy(role, "", "the copy the seed names"))
			second := rig.keep(role, outboxCopy(role, "", "the copy past the scan bound"))
			seeding := rig.listeners[0].cfg
			seeding.keptScanMax = 1
			if row.cold {
				sweepAgain(t, seeding, newKeptRoleSweep())
				rig.moveClock(roleKeepWindow + time.Minute)
				drain := rig.listeners[1].cfg
				head, err := readKeptLaneHead(rig.ctx, rig.client(), lane)
				if err != nil {
					t.Fatalf("read role %s's lane head: %v", role, err)
				}
				if _, err := walkKeptRole(rig.ctx, drain, lane, "", session.SessionEntry{}, head, drain.now, func(func()) {}); err != nil {
					t.Fatalf("drain role %s's lane: %v", role, err)
				}
			} else {
				rig.moveClock(roleKeepWindow + time.Minute)
				sweepAgain(t, seeding, newKeptRoleSweep())
			}
			rig.waitPassed(role, second.sequence)
			notices := rig.expiryNotices(role)
			at := func(seq uint64) int {
				return slices.IndexFunc(notices, func(n storedNotice) bool { return n.notice.Sequence == seq })
			}
			if a, b := at(first.sequence), at(second.sequence); a < 0 || b < 0 || a > b {
				t.Fatalf("role %s's expiry notices are %+v, want one for the copy at %d and then one for the copy at %d", role, notices, first.sequence, second.sequence)
			}
		})
	}
}
