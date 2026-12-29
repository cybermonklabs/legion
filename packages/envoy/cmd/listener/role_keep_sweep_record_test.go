package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/streamfloor"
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
// end, and one of another form must each be refused, so the pass seeds. A record written under
// another leader of the stream is refused too, so the pass seeds, but the copy it names is carried
// and the pass still names it, since this leader's reads can pass over a copy damaged on its own
// disk.
func TestAnUnusableRecordFallsBackToSeeding(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name             string
		adopted, carried bool
		spoil            func(*bus.KeptSweepStart)
		version          int
	}{
		{name: "control: a usable record", adopted: true},
		{name: "a record of another stream", spoil: func(s *bus.KeptSweepStart) { s.Stream += "-other" }},
		{name: "a ThroughAt that is not the store time at Through", spoil: func(s *bus.KeptSweepStart) { s.ThroughAt = s.ThroughAt.Add(time.Second) }},
		{name: "a Through past the stream's end", spoil: func(s *bus.KeptSweepStart) { s.Through += 1000 }},
		{name: "a record of another leader's reads", carried: true, spoil: func(s *bus.KeptSweepStart) { s.Leader += "-former" }},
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
			leader, err := harness.client.StreamLeader(ctx)
			if err != nil {
				t.Fatal(err)
			}
			start := bus.KeptSweepStart{Stream: stream, Through: held, ThroughAt: stored.Time, Leader: leader.Name, LeaderSince: leader.Since, Held: []bus.KeptSweepLane{{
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
			switch {
			case (row.adopted || row.carried) && !named:
				t.Fatalf("the pass did not hold role %s's copy at %d by sequence, want the record adopted or its copy carried", role, held)
			case !row.adopted && !row.carried && (named || !open.unseen):
				t.Fatalf("the pass holds role %s's copy at %d by sequence (%v) and its stretch %+v, want the record refused and the lane held unseen", role, held, named, open)
			}
		})
	}
}

type keptPrefixRead struct {
	start uint64
	at    time.Time
}

type storedReadTap struct {
	conn    *natsgo.Conn
	sub     *natsgo.Subscription
	mu      sync.Mutex
	handled int64
	prefix  []keptPrefixRead
	exact   []uint64
}

func tapStoredReads(t *testing.T, url string) *storedReadTap {
	t.Helper()
	tap := &storedReadTap{conn: testnats.Connect(t, url)}
	t.Cleanup(tap.conn.Close)
	sub, err := tap.conn.Subscribe("$JS.API.STREAM.MSG.GET."+bus.Stream, func(msg *natsgo.Msg) {
		var request struct {
			Seq   uint64          `json:"seq"`
			Next  string          `json:"next_by_subj"`
			Last  string          `json:"last_by_subj"`
			Start json.RawMessage `json:"start_time"`
		}
		decoded := json.Unmarshal(msg.Data, &request) == nil
		tap.mu.Lock()
		defer tap.mu.Unlock()
		tap.handled++
		if decoded && request.Next == bus.KeptTopicPrefix+">" {
			tap.prefix = append(tap.prefix, keptPrefixRead{start: request.Seq, at: time.Now()})
		}
		if decoded && request.Seq != 0 && request.Next == "" && request.Last == "" && len(request.Start) == 0 {
			tap.exact = append(tap.exact, request.Seq)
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

// exactReadsAt is how many reads of seq alone, with no subject and no start time, the server
// received. Call it after settled.
func (tap *storedReadTap) exactReadsAt(seq uint64) int {
	tap.mu.Lock()
	defer tap.mu.Unlock()
	n := 0
	for _, read := range tap.exact {
		if read == seq {
			n++
		}
	}
	return n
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
			leader, err := client.StreamLeader(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if err := client.PublishKeptSweepStart(ctx, bus.KeptSweepStart{Stream: stream, Through: stuck, ThroughAt: stored.Time, Leader: leader.Name, LeaderSince: leader.Since, Held: []bus.KeptSweepLane{{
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
			// A read of the kept prefix from the record's copy itself is KeptMessageAt reading that copy
			// back at its own sequence, which answers the one message there; a walk from the record
			// starts at its Through+1.
			var below []uint64
			for _, read := range walk {
				if read.start < floor && read.start != stuck {
					below = append(below, read.start)
				}
			}
			if len(below) != 0 || !skipped {
				t.Fatalf("the server received reads of the kept prefix from %v, below the floor %d and not at the record's copy %d, and the pass logged skipped=%v; want no such read and the skipped walk logged", below, floor, stuck, skipped)
			}
		})
	}
}

// keptDrainRig is a listener whose role forwards land on forwards, in order, and whose role has a
// live holder once claim runs.
type keptDrainRig struct {
	harness  listenerDeliveryHarness
	cfg      listenerDeliveryHandlerConfig
	forwards chan string
	role     string
	holder   string
}

func newKeptDrainRig(t *testing.T, name string) *keptDrainRig {
	t.Helper()
	harness, _ := heldSessionHarness(t, setupPublishTestClient(t))
	return newKeptDrainRigOn(t, name, harness)
}

func newKeptDrainRigOn(t *testing.T, name string, harness listenerDeliveryHarness) *keptDrainRig {
	t.Helper()
	rig := &keptDrainRig{harness: harness, forwards: make(chan string, 16), role: name + "-" + id.New(), holder: "ses_" + strings.ReplaceAll(name, "-", "_") + "_holder"}
	cfg := harness.config
	cfg.forwardRole = inlineForward(func(_ string, item contracts.Envelope, _ string, _ time.Duration) error {
		rig.forwards <- item.EventID
		return nil
	})
	rig.cfg = wireTestRoleForwarder(t, cfg)
	return rig
}

func (r *keptDrainRig) keep(t *testing.T, role, what string) (contracts.Envelope, uint64) {
	t.Helper()
	item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, what+"."+id.New())
	kept, err := keepRoleMessage(r.cfg, role, item, bus.Keep{})
	if err != nil {
		t.Fatalf("keep a copy on role %s's lane: %v", role, err)
	}
	return item, kept.sequence
}

func (r *keptDrainRig) claimAndWalk(t *testing.T) roleKeepDrainResult {
	t.Helper()
	claimRoleWith(t, r.harness, r.holder, r.role, liveRoleActEntry)
	return r.walk(t)
}

// walk runs one drain of the role's lane for its holder, which claim made.
func (r *keptDrainRig) walk(t *testing.T) roleKeepDrainResult {
	t.Helper()
	ctx := testwait.Context(t)
	lane := keptLane{role: r.role}
	head, err := readKeptLaneHead(ctx, r.harness.client, lane)
	if err != nil {
		t.Fatalf("read role %s's lane head: %v", r.role, err)
	}
	result, err := walkKeptRole(ctx, r.cfg, lane, r.holder, liveRoleActEntry, head, time.Now, reportsInline)
	if err != nil {
		t.Fatalf("drain role %s: %v (log:\n%s)", r.role, err, r.harness.logs.String())
	}
	return result
}

// forwardsSoFar is every forward the rig's drains made, in order. A drain forwards inline, so once
// walk returns its forwards are all here.
func (r *keptDrainRig) forwardsSoFar() []string {
	var forwarded []string
	for {
		select {
		case event := <-r.forwards:
			forwarded = append(forwarded, event)
		default:
			return forwarded
		}
	}
}

// publishIndexNaming gives the listener an index that names the copies at seqs on lane, as a pass
// under the leader that leads would, through the stream's newest message.
func publishIndexNaming(t *testing.T, cfg listenerDeliveryHandlerConfig, lane keptLane, seqs ...uint64) {
	t.Helper()
	ctx := testwait.Context(t)
	client := cfg.client
	stream, _, last, err := client.StreamPosition(ctx)
	if err != nil {
		t.Fatalf("read the stream's position: %v", err)
	}
	end, err := client.StoredMessageAt(ctx, last)
	if err != nil {
		t.Fatalf("read the newest message at %d: %v", last, err)
	}
	leader, err := client.StreamLeader(ctx)
	if err != nil {
		t.Fatalf("read the stream's leader: %v", err)
	}
	var walk keptCopyWalk
	for _, seq := range seqs {
		stored, err := client.StoredMessageAt(ctx, seq)
		if err != nil {
			t.Fatalf("read the copy at %d: %v", seq, err)
		}
		walk.add(lane, walkedKeptCopy{seq: seq, stored: stored.Time, window: keptCopyWindow(stored)})
	}
	cfg.keptIndex.publish(walk, 1, last, end.Time, stream, leader)
}

// givenUpRanges is each given-up notice's stretch and reason.
func givenUpRanges(notices []bus.KeptLaneGivenUp) []string {
	ranges := make([]string, 0, len(notices))
	for _, notice := range notices {
		ranges = append(ranges, fmt.Sprintf("%d-%d %s", notice.From, notice.Through, notice.Reason))
	}
	return ranges
}

// restOnFormerLeader makes the listener's index rest on the reads of a leader that no longer leads.
func restOnFormerLeader(x *keptLaneIndex) {
	x.mu.Lock()
	defer x.mu.Unlock()
	x.leader = bus.StreamLeader{Name: "a-former-leader", Since: time.Unix(1, 0)}
}

// TestADrainUnderTheIndexOfAPassThatFoundNoKeptCopyForwardsTheCopy runs one sweep pass over a
// stream that holds no kept copy, so the pass publishes an index through sequence 0, which is no
// message. It then keeps a copy on a role's lane, and a holder claims the role. The drain reads the
// lane under that index: the index rests on no message a leader could fail to read, so the drain
// must read the lane from its cursor and forward the copy once, with no failed read. Sequence 0 is
// not a read the server takes (it answers "bad request"), so a drain that asks the stream about the
// index's end fails and the walk returns an error.
func TestADrainUnderTheIndexOfAPassThatFoundNoKeptCopyForwardsTheCopy(t *testing.T) {
	t.Parallel()
	rig := newKeptDrainRig(t, "index-at-zero")
	ctx := testwait.Context(t)
	lane := keptLane{role: rig.role}
	if end, _, err := rig.harness.client.NewestKeptPosition(ctx); err != nil || end.Sequence != 0 {
		t.Fatalf("UNKNOWN: the newest kept message is at %d (%v), want none, so that the pass reads through no message", end.Sequence, err)
	}
	sweepAgain(t, rig.cfg, newKeptRoleSweep())
	if view := rig.cfg.keptIndex.view(lane); !view.ready || view.through != 0 {
		t.Fatalf("UNKNOWN: the pass left an index that is ready %v, through %d; want a published index through 0 (log:\n%s)", view.ready, view.through, rig.harness.logs.String())
	}
	item, _ := rig.keep(t, rig.role, "a copy kept after a pass that found none")

	result := rig.claimAndWalk(t)

	if forwarded := rig.forwardsSoFar(); !slices.Equal(forwarded, []string{item.EventID}) || result.forwarded != 1 || result.end == roleKeepDrainFailed {
		t.Fatalf("the drain forwarded %v (%d forwards) and ended %v, want %s once and no failed drain (log:\n%s)", forwarded, result.forwarded, result.end, item.EventID, rig.harness.logs.String())
	}
	if logs := rig.harness.logs.String(); strings.Contains(logs, "bad request") {
		t.Fatalf("the listener logged a refused read; want none (log:\n%s)", logs)
	}
}

// TestACopyBelowTheReadFloorIsDeliveredAfterALeaderChangeWithNoNotice keeps a copy no drain ended
// and, two seconds later, a copy on another lane, then sets the floor of the sweep's reads past the
// copy with one bound alone, as a copy older than four hours, or behind the stream's newest 300 MB,
// lies below it: the time row sets one second, the byte row one byte, and each row first proves that
// its bound puts the floor past the copy and that the other bound, as set, does not. No pass runs, so
// no drain reads the lane before the leader changes: the listener's index names the copy, as a
// pass's reads would, and rests on a former leader's reads. A holder then claims the role, and its
// one drain reads the lane from its cursor, however old: it must store no given-up notice, leave the
// cursor at or past the copy naming no notice, and forward the copy once. Its control is a build
// that keeps the floor in the drain: that drain stores a notice from the lane's start to below the
// floor, which holds the copy, and moves the cursor there naming it, so the check of the notices and
// the cursor fails on them.
func TestACopyBelowTheReadFloorIsDeliveredAfterALeaderChangeWithNoNotice(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		age   time.Duration
		bytes uint64
	}{
		{name: "the time floor", age: time.Second},
		{name: "the byte floor", bytes: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newKeptDrainRig(t, "floor-gone")
			ctx := testwait.Context(t)
			client := rig.harness.client
			item, stuck := rig.keep(t, rig.role, "a copy older than the read floor")
			time.Sleep(2 * time.Second)
			rig.keep(t, rig.role+"-later", "a copy past the read floor")
			rig.cfg.keptFloorAge, rig.cfg.keptFloorBytes = row.age, row.bytes
			const everyByte, everyMessage = uint64(1) << 50, 100 * 24 * time.Hour
			timeFloor, timeErr := client.ReadFloorNow(ctx, streamfloor.Bounds{Window: rig.cfg.keptFloorBounds().Window, Bytes: everyByte})
			byteFloor, bytesErr := client.ReadFloorNow(ctx, streamfloor.Bounds{Window: everyMessage, Bytes: rig.cfg.keptFloorBounds().Bytes})
			byTime, byBytes := timeFloor.Seq, byteFloor.Seq
			own, other := byTime, byBytes
			if row.bytes != 0 {
				own, other = byBytes, byTime
			}
			if timeErr != nil || bytesErr != nil || own <= stuck || other > stuck {
				t.Fatalf("UNKNOWN: the time bound puts the read floor at %d (%v) and the byte bound at %d (%v); want the row's bound alone past the copy at %d", byTime, timeErr, byBytes, bytesErr, stuck)
			}
			publishIndexNaming(t, rig.cfg, keptLane{role: rig.role}, stuck)
			restOnFormerLeader(rig.cfg.keptIndex)
			gaveUp := func() int64 {
				t.Helper()
				return max(counterValue(t, metricsBody(t, rig.harness), "test_role_kept_sweep_floor_gave_up"), 0)
			}
			before := gaveUp()

			result := rig.claimAndWalk(t)

			notices := givenUpNoticesOf(t, client, rig.role)
			cursor, err := client.ReadKeptRoleCursor(ctx, rig.role)
			if len(notices) != 0 || err != nil || cursor.Cursor.Kept < stuck || cursor.Cursor.GivenUp != "" {
				t.Fatalf("the drain stored the given-up notices %v and left role %s's cursor at %+v (%v); want no notice and the cursor at or past the copy at %d, naming no notice: the copy below the floor is still in the stream", givenUpRanges(notices), rig.role, cursor.Cursor, err, stuck)
			}
			if after := gaveUp(); after != before {
				t.Fatalf("the drain moved the given-up counter from %d to %d, want no move", before, after)
			}
			if forwarded := rig.forwardsSoFar(); !slices.Equal(forwarded, []string{item.EventID}) || result.forwarded != 1 {
				t.Fatalf("the drain forwarded %v (%d forwards), want %s once", forwarded, result.forwarded, item.EventID)
			}
		})
	}
}

// TestACopyAFormerLeaderPassedOverIsDeliveredBeforeTheCopyItsIndexNames keeps two copies on a
// role's lane and gives the listener an index that names only the second and says the stretch
// before it holds no copy, as the reads of a leader that passed over the first, damaged on its own
// disk, would. Under another leader the index's word on that stretch counts for nothing: the drain
// reads the lane from its cursor and must forward the first copy, then the second. The control row
// leaves the index under the leader that leads, so the index's word stands and the first copy is
// not forwarded first.
func TestACopyAFormerLeaderPassedOverIsDeliveredBeforeTheCopyItsIndexNames(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		changed bool
	}{
		{name: "the leader changed", changed: true},
		{name: "control: the index's leader still leads"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newKeptDrainRig(t, "passed-over")
			ctx := testwait.Context(t)
			client := rig.harness.client
			passed, _ := rig.keep(t, rig.role, "the copy the former leader passed over")
			named, second := rig.keep(t, rig.role, "the copy the index names")
			rig.keep(t, rig.role+"-later", "a copy past the index's copies")
			stream, _, last, err := client.StreamPosition(ctx)
			if err != nil {
				t.Fatalf("read the stream's position: %v", err)
			}
			namedAt, err := client.StoredMessageAt(ctx, second)
			if err != nil {
				t.Fatalf("read the named copy at %d: %v", second, err)
			}
			end, err := client.StoredMessageAt(ctx, last)
			if err != nil {
				t.Fatalf("read the newest message at %d: %v", last, err)
			}
			leader, err := client.StreamLeader(ctx)
			if err != nil {
				t.Fatalf("read the stream's leader: %v", err)
			}
			lane := keptLane{role: rig.role}
			var walk keptCopyWalk
			walk.add(lane, walkedKeptCopy{seq: second, stored: namedAt.Time, window: keptCopyWindow(namedAt)})
			rig.cfg.keptIndex.publish(walk, 1, last, end.Time, stream, leader)
			if row.changed {
				restOnFormerLeader(rig.cfg.keptIndex)
			}
			rig.claimAndWalk(t)
			first := testwait.Receive(t, "the drain's first forward", rig.forwards)
			if !row.changed {
				if first == passed.EventID {
					t.Fatalf("control: under the leader the index rests on, the drain forwarded the copy the index says is not there (%s) first; want the index's word to stand", first)
				}
				return
			}
			if first != passed.EventID {
				t.Fatalf("under another leader the drain forwarded %s first, want %s, the copy before the one the index names: the former leader's word on that stretch counts for nothing", first, passed.EventID)
			}
			if next := testwait.Receive(t, "the drain's second forward", rig.forwards); next != named.EventID {
				t.Fatalf("the drain forwarded %s second, want %s, the copy the index names", next, named.EventID)
			}
			if notices := givenUpNoticesOf(t, client, rig.role); len(notices) != 0 {
				t.Fatalf("the drain stored the given-up notices %+v, want none", notices)
			}
		})
	}
}

// TestANamedCopyIsReadAtItsSequenceAloneAndGivenUpOnlyOnceItLeft keeps three copies on a role's
// lane, then a copy on another lane, and gives the listener an index that names the three. The
// drain reads the second copy at its sequence alone: the server must receive a read of that
// sequence with no subject and no start time, and no read of the kept prefix by its wildcard filter
// that starts there, the read that, where the copy has left, walks every block to the next kept
// message. In the first row the index rests on the reads of the leader that leads. In the second it
// rests on a former leader's reads, so the drain reads the lane from its cursor, and once the first
// copy is forwarded, the copy the index names right after it is read at its sequence. In both rows
// the drain forwards the three copies in order with no notice. In the control row the second copy
// is deleted from the stream before the drain, and the stream's first sequence stays below it, so
// only the copy's own read can show that it left. A leader that answers that it holds nothing at a
// copy shows only that it cannot read it, as for a copy damaged on its own disk: the drain forwards
// the first copy, stores no notice, leaves the cursor at the first copy and waits at the second.
// Once the second copy's keep time is over, a drain gives that copy alone up in one notice, with
// reason missing, and forwards the third.
func TestANamedCopyIsReadAtItsSequenceAloneAndGivenUpOnlyOnceItLeft(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name            string
		former, removed bool
	}{
		{name: "the named copy stands"},
		{name: "the index rests on a former leader's reads", former: true},
		{name: "control: the named copy left the stream", removed: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newKeptDrainRig(t, "named-read")
			ctx := testwait.Context(t)
			client := rig.harness.client
			before, beforeSeq := rig.keep(t, rig.role, "the copy before the named one")
			named, namedSeq := rig.keep(t, rig.role, "the named copy")
			after, afterSeq := rig.keep(t, rig.role, "the copy after it")
			rig.keep(t, rig.role+"-later", "a copy past the lane")
			publishIndexNaming(t, rig.cfg, keptLane{role: rig.role}, beforeSeq, namedSeq, afterSeq)
			if row.former {
				restOnFormerLeader(rig.cfg.keptIndex)
			}
			namedAt, err := client.StoredMessageAt(ctx, namedSeq)
			if err != nil {
				t.Fatalf("read the named copy at %d: %v", namedSeq, err)
			}
			if row.removed {
				if err := client.JS().DeleteMsg(bus.Stream, namedSeq, natsgo.Context(ctx)); err != nil {
					t.Fatalf("delete the named copy at %d: %v", namedSeq, err)
				}
				if _, first, _, err := client.StreamPosition(ctx); err != nil || first >= namedSeq {
					t.Fatalf("UNKNOWN: after the delete the stream's first sequence is %d (%v), want below the named copy at %d, so that only the copy's own read can show that it left", first, err, namedSeq)
				}
			}
			tap := tapStoredReads(t, client.Conn.ConnectedUrl())

			result := rig.claimAndWalk(t)

			_, prefix := tap.settled(t)
			fromCopy := 0
			for _, read := range prefix {
				if read.start == namedSeq {
					fromCopy++
				}
			}
			if alone := tap.exactReadsAt(namedSeq); alone == 0 || fromCopy != 0 {
				t.Fatalf("the server received %d reads of the named copy's sequence %d alone and %d reads of the kept prefix by its wildcard filter from it; want at least one and none: a named copy is read at its sequence alone", alone, namedSeq, fromCopy)
			}
			notices := givenUpRanges(givenUpNoticesOf(t, client, rig.role))
			if !row.removed {
				if forwarded := rig.forwardsSoFar(); !slices.Equal(forwarded, []string{before.EventID, named.EventID, after.EventID}) || result.forwarded != 3 || len(notices) != 0 {
					t.Fatalf("the drain forwarded %v (%d forwards) and stored the given-up notices %v; want %s, %s, then %s, and no notice: each named copy stands", forwarded, result.forwarded, notices, before.EventID, named.EventID, after.EventID)
				}
				return
			}
			cursor, err := client.ReadKeptRoleCursor(ctx, rig.role)
			if forwarded := rig.forwardsSoFar(); !slices.Equal(forwarded, []string{before.EventID}) || len(notices) != 0 || err != nil || cursor.Cursor.Kept != beforeSeq || result.end != roleKeepCopyWaits || result.waiting != namedSeq {
				t.Fatalf("with the named copy at %d deleted and its keep time not over, the drain forwarded %v, stored the given-up notices %v, left the cursor at %+v (%v), ended %v and waits at %d; want %s alone, no notice, the cursor at %d and the drain waiting at the copy (log:\n%s)", namedSeq, forwarded, notices, cursor.Cursor, err, result.end, result.waiting, before.EventID, beforeSeq, rig.harness.logs.String())
			}
			over := namedAt.Time.Add(maxRoleKeepWindow + time.Minute)
			rig.cfg.now = func() time.Time { return over }
			result = rig.walk(t)
			want := fmt.Sprintf("%d-%d %s", namedSeq, namedSeq, bus.KeptGivenUpMissing)
			if notices := givenUpRanges(givenUpNoticesOf(t, client, rig.role)); !slices.Equal(notices, []string{want}) {
				t.Fatalf("once the named copy's keep time is over the drain stored the given-up notices %v, want %s", notices, want)
			}
			if forwarded := rig.forwardsSoFar(); !slices.Equal(forwarded, []string{after.EventID}) || result.forwarded != 1 {
				t.Fatalf("once the named copy's keep time is over the drain forwarded %v (%d forwards), want %s once", forwarded, result.forwarded, after.EventID)
			}
		})
	}
}

// TestACarriedCopyGivesWayToAFreshReadAndGoesWhenTheStreamWentBack gives a listener's sweep copies
// to carry, as a pass under a new leader, or one that cannot read back its last end, leaves them,
// and runs a pass. The stream holds a copy on another lane, a copy of the role, then a later copy on
// a third lane. In the first row the sweep carries the role's copy's sequence with an older store
// time, a position read before the stream's sequences went back, and rests on the later copy as it
// stands: the pass reads the role's copy at that sequence itself, so its index must name the copy
// once, with the store time the pass read, and a drain forwards it with no notice. In the second row
// the sweep carries a copy of the role at the first copy's sequence and rests on a store time the
// stream does not hold at the later copy's sequence, which shows that the stream went back past the
// carried copies: the pass must drop them, so its index names the role's copy alone, and a drain
// forwards it with no notice. The control row rests on the later copy as it stands, so the carried
// copy stays, and the index names it before the role's copy.
func TestACarriedCopyGivesWayToAFreshReadAndGoesWhenTheStreamWentBack(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name         string
		atCopy, gone bool
	}{
		{name: "a fresh read at a carried sequence", atCopy: true},
		{name: "the stream went back past the carried copies", gone: true},
		{name: "control: the carried copies' end stands"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newKeptDrainRig(t, "carried")
			ctx := testwait.Context(t)
			client := rig.harness.client
			_, earlierSeq := rig.keep(t, rig.role+"-earlier", "a copy before the role's")
			item, copySeq := rig.keep(t, rig.role, "the role's copy")
			_, laterSeq := rig.keep(t, rig.role+"-later", "a copy past the role's")
			stream, err := client.StreamID(ctx)
			if err != nil {
				t.Fatalf("read the stream's identity: %v", err)
			}
			read := func(seq uint64) bus.StoredMessage {
				t.Helper()
				stored, err := client.StoredMessageAt(ctx, seq)
				if err != nil {
					t.Fatalf("read the message at %d: %v", seq, err)
				}
				return stored
			}
			copyAt, later := read(copySeq), read(laterSeq)
			lane := keptLane{role: rig.role}
			carriedSeq := earlierSeq
			if row.atCopy {
				carriedSeq = copySeq
			}
			stale := walkedKeptCopy{seq: carriedSeq, stored: copyAt.Time.Add(-time.Hour), window: roleKeepWindow}
			var carried keptCopyWalk
			carried.add(lane, stale)
			carried.read = walkedKeptCopy{seq: laterSeq, stored: later.Time}
			if row.gone {
				carried.read.stored = later.Time.Add(time.Second)
			}
			sweep := newKeptRoleSweep()
			sweep.stream, sweep.carried = stream, carried

			sweepAgain(t, rig.cfg, sweep)

			view := rig.cfg.keptIndex.view(lane)
			want := []walkedKeptCopy{{seq: copySeq, stored: copyAt.Time}}
			if !row.atCopy && !row.gone {
				want = append([]walkedKeptCopy{stale}, want...)
			}
			if !view.ready || !slices.EqualFunc(view.named, want, func(a, b walkedKeptCopy) bool { return a.seq == b.seq && a.stored.Equal(b.stored) }) {
				t.Fatalf("the pass's index (ready %v) names %+v of role %s's lane, want %+v (log:\n%s)", view.ready, view.named, rig.role, want, rig.harness.logs.String())
			}
			if !row.atCopy && !row.gone {
				return
			}
			result := rig.claimAndWalk(t)
			if forwarded, notices := rig.forwardsSoFar(), givenUpRanges(givenUpNoticesOf(t, client, rig.role)); !slices.Equal(forwarded, []string{item.EventID}) || result.forwarded != 1 || len(notices) != 0 {
				t.Fatalf("the drain forwarded %v (%d forwards) and stored the given-up notices %v, want %s once and no notice", forwarded, result.forwarded, notices, item.EventID)
			}
		})
	}
}

// TestACopyOfTheLaneAtANamedSequenceIsTheLanesNextCopy keeps two copies of a role, one right after
// the other, then a copy on another lane and a later copy, and gives the listener an index that
// names the first copy with the store time the stream holds and the second with an older one, as a
// pass that read before the stream's sequences went back past the second would, through the copy
// on the other lane. That copy is then deleted from inside the stream, so the index's end shows
// neither that it stands nor that it left, and a drain reads the index by its named copies alone.
// Right after the first copy the drain reads the second's sequence alone and finds a copy of the
// role's lane with another store time: that copy is the lane's next, so the drain must forward both
// copies in order with no notice. The control row names the second copy with the store time the
// stream holds.
func TestACopyOfTheLaneAtANamedSequenceIsTheLanesNextCopy(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		stale bool
	}{
		{name: "the index names an older store time at the second copy's sequence", stale: true},
		{name: "control: the index names the second copy's store time"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newKeptDrainRig(t, "same-lane-at-named")
			ctx := testwait.Context(t)
			client := rig.harness.client
			first, firstSeq := rig.keep(t, rig.role, "the role's first copy")
			second, secondSeq := rig.keep(t, rig.role, "the copy the stream holds at the named sequence")
			_, endSeq := rig.keep(t, rig.role+"-other", "the copy the index rests on")
			rig.keep(t, rig.role+"-later", "a copy past the index's end")
			if secondSeq != firstSeq+1 {
				t.Fatalf("UNKNOWN: the role's copies are at %d and %d, want them next to each other, so that the drain reads the second at its sequence alone", firstSeq, secondSeq)
			}
			stream, err := client.StreamID(ctx)
			if err != nil {
				t.Fatalf("read the stream's identity: %v", err)
			}
			leader, err := client.StreamLeader(ctx)
			if err != nil {
				t.Fatalf("read the stream's leader: %v", err)
			}
			read := func(seq uint64) bus.StoredMessage {
				t.Helper()
				stored, err := client.StoredMessageAt(ctx, seq)
				if err != nil {
					t.Fatalf("read the message at %d: %v", seq, err)
				}
				return stored
			}
			firstAt, secondAt, end := read(firstSeq), read(secondSeq), read(endSeq)
			named := secondAt.Time
			if row.stale {
				named = named.Add(-time.Hour)
			}
			lane := keptLane{role: rig.role}
			var walk keptCopyWalk
			walk.add(lane, walkedKeptCopy{seq: firstSeq, stored: firstAt.Time, window: keptCopyWindow(firstAt)})
			walk.add(lane, walkedKeptCopy{seq: secondSeq, stored: named, window: keptCopyWindow(secondAt)})
			rig.cfg.keptIndex.publish(walk, 1, endSeq, end.Time, stream, leader)
			if err := client.JS().DeleteMsg(bus.Stream, endSeq); err != nil {
				t.Fatalf("delete the copy the index rests on at %d: %v", endSeq, err)
			}
			_, _, last, err := client.StreamPosition(ctx)
			if err != nil {
				t.Fatalf("read the stream's position: %v", err)
			}
			if view, err := keptLaneView(ctx, rig.cfg, lane, stream, last); err != nil || view.ready || len(view.named) != 2 {
				t.Fatalf("UNKNOWN: with the index's end deleted the drain's view (ready %v, %v) names %+v, want only the two named copies", view.ready, err, view.named)
			}
			result := rig.claimAndWalk(t)
			if forwarded, notices := rig.forwardsSoFar(), givenUpRanges(givenUpNoticesOf(t, client, rig.role)); !slices.Equal(forwarded, []string{first.EventID, second.EventID}) || result.forwarded != 2 || len(notices) != 0 {
				t.Fatalf("the drain forwarded %v (%d forwards) and stored the given-up notices %v, want %s, then %s, and no notice (log:\n%s)", forwarded, result.forwarded, notices, first.EventID, second.EventID, rig.harness.logs.String())
			}
		})
	}
}

// TestAGoneCarriedEndDropsNoNameARecordGives gives a listener's sweep a copy to carry whose reads
// rest on a message the stream no longer holds as they saw it: another store time stands at its
// sequence. The stream holds a copy on another lane, a copy of the role, a copy on a third lane and a
// later copy, then a record of another leader's reads that names the role's copy and rests on the
// third lane's copy as it stands. The role's copy is then deleted from inside the stream, so the
// pass reads no copy there and only the record names it. The pass must drop the copy it carried,
// whose end is gone, and keep the record's copy, whose end stands: its index names the role's copy
// alone. The first row's carried end lies past the record's; the second's is at the record's end's
// sequence with another store time; the third row carries no copy, only the gone end, as a pass that
// carried no name and ended before it adopted the record would leave it. In the control row the
// carried copy's end stands, so the index names both.
func TestAGoneCarriedEndDropsNoNameARecordGives(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name              string
		gone, atIt, empty bool
	}{
		{name: "the carried copy's end is gone", gone: true},
		{name: "the carried copy's end is gone at the record's end's sequence", gone: true, atIt: true},
		{name: "a carry of no copy rests on a gone end", gone: true, empty: true},
		{name: "control: the carried copy's end stands"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newKeptDrainRig(t, "carried-record")
			ctx := testwait.Context(t)
			client := rig.harness.client
			_, earlierSeq := rig.keep(t, rig.role+"-earlier", "a copy before the role's")
			_, copySeq := rig.keep(t, rig.role, "the copy the record names")
			_, midSeq := rig.keep(t, rig.role+"-mid", "the copy the record rests on")
			_, laterSeq := rig.keep(t, rig.role+"-later", "a copy past the record's end")
			stream, err := client.StreamID(ctx)
			if err != nil {
				t.Fatalf("read the stream's identity: %v", err)
			}
			leader, err := client.StreamLeader(ctx)
			if err != nil {
				t.Fatalf("read the stream's leader: %v", err)
			}
			read := func(seq uint64) bus.StoredMessage {
				t.Helper()
				stored, err := client.StoredMessageAt(ctx, seq)
				if err != nil {
					t.Fatalf("read the message at %d: %v", seq, err)
				}
				return stored
			}
			copyAt, mid, later := read(copySeq), read(midSeq), read(laterSeq)
			lane := keptLane{role: rig.role}
			if err := client.PublishKeptSweepStart(ctx, bus.KeptSweepStart{Stream: stream, Through: midSeq, ThroughAt: mid.Time, Leader: leader.Name + "-former", LeaderSince: leader.Since, Held: []bus.KeptSweepLane{{
				Subject: lane.subject(),
				Copies:  []bus.KeptSweepCopy{{Seq: copySeq, Stored: copyAt.Time, Window: roleKeepWindow}},
			}}}); err != nil {
				t.Fatalf("write the record: %v", err)
			}
			if err := client.JS().DeleteMsg(bus.Stream, copySeq); err != nil {
				t.Fatalf("delete the role's copy at %d: %v", copySeq, err)
			}
			stale := walkedKeptCopy{seq: earlierSeq, stored: copyAt.Time.Add(-time.Hour), window: roleKeepWindow}
			var carried keptCopyWalk
			if !row.empty {
				carried.add(lane, stale)
			}
			carried.read = walkedKeptCopy{seq: laterSeq, stored: later.Time}
			if row.atIt {
				carried.read = walkedKeptCopy{seq: midSeq, stored: mid.Time}
			}
			if row.gone {
				carried.read.stored = carried.read.stored.Add(time.Second)
			}
			sweep := newKeptRoleSweep()
			sweep.stream, sweep.carried = stream, carried

			sweepAgain(t, rig.cfg, sweep)

			view := rig.cfg.keptIndex.view(lane)
			want := []walkedKeptCopy{{seq: copySeq, stored: copyAt.Time}}
			if !row.gone {
				want = append([]walkedKeptCopy{stale}, want...)
			}
			if !view.ready || !slices.EqualFunc(view.named, want, func(a, b walkedKeptCopy) bool { return a.seq == b.seq && a.stored.Equal(b.stored) }) {
				t.Fatalf("the pass's index (ready %v) names %+v of role %s's lane, want %+v (log:\n%s)", view.ready, view.named, rig.role, want, rig.harness.logs.String())
			}
		})
	}
}

// TestAnIndexAPassPublishedKeepsItsNamesWhereNoRecordHoldsThem gives the listener an index that
// names two copies of a role, with copies on other lanes around them, as a pass that published its
// index and ended before it recorded its state would leave: no record names the copies. The first
// copy is then deleted from inside the stream, so the next pass reads nothing at its sequence, as a
// leader on whose disk it is damaged reads nothing there. Whether the index rests on a former
// leader's reads or on those of the leader that leads, which can fail to read back a copy its own
// reads named, the pass must publish an index that still names the first copy, and a drain must
// wait at it with no forward and no notice. In the control row another store time stands at the
// index's end, which shows that the stream went back past it: the pass carries none of its names,
// and its index names the second copy alone.
func TestAnIndexAPassPublishedKeepsItsNamesWhereNoRecordHoldsThem(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name         string
		former, gone bool
	}{
		{name: "the index rests on a former leader's reads", former: true},
		{name: "the index rests on the reads of the leader that leads"},
		{name: "control: the index's end is gone", gone: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newKeptDrainRig(t, "unrecorded-index")
			ctx := testwait.Context(t)
			client := rig.harness.client
			rig.keep(t, rig.role+"-earlier", "a copy before the role's")
			_, firstSeq := rig.keep(t, rig.role, "the copy the next pass cannot read")
			_, secondSeq := rig.keep(t, rig.role, "the copy after it")
			rig.keep(t, rig.role+"-later", "a copy past the role's")
			lane := keptLane{role: rig.role}
			publishIndexNaming(t, rig.cfg, lane, firstSeq, secondSeq)
			if row.former {
				restOnFormerLeader(rig.cfg.keptIndex)
			}
			if row.gone {
				x := rig.cfg.keptIndex
				x.mu.Lock()
				x.throughAt = x.throughAt.Add(time.Second)
				x.mu.Unlock()
			}
			if _, found, err := client.ReadKeptSweepStart(ctx); err != nil || found {
				t.Fatalf("UNKNOWN: the stream holds a sweep record (found %v, %v), want none, so that only the index names the copies", found, err)
			}
			if err := client.JS().DeleteMsg(bus.Stream, firstSeq); err != nil {
				t.Fatalf("delete the copy at %d: %v", firstSeq, err)
			}

			sweepAgain(t, rig.cfg, newKeptRoleSweep())

			var named []uint64
			for _, walked := range rig.cfg.keptIndex.view(lane).named {
				named = append(named, walked.seq)
			}
			want := []uint64{firstSeq, secondSeq}
			if row.gone {
				want = want[1:]
			}
			if !slices.Equal(named, want) {
				t.Fatalf("the pass's index names role %s's copies at %v, want %v (log:\n%s)", rig.role, named, want, rig.harness.logs.String())
			}
			if row.gone {
				return
			}
			result := rig.claimAndWalk(t)
			if forwarded, notices := rig.forwardsSoFar(), givenUpRanges(givenUpNoticesOf(t, client, rig.role)); len(forwarded) != 0 || len(notices) != 0 || result.end != roleKeepCopyWaits || result.waiting != firstSeq {
				t.Fatalf("the drain forwarded %v, stored the given-up notices %v, ended %v and waits at %d; want no forward, no notice and the drain waiting at the copy at %d", forwarded, notices, result.end, result.waiting, firstSeq)
			}
		})
	}
}

// TestAFormerLeadersSearchProgressDoesNotCloseAStretchOfTheNextLeadersRecord gives the listener's
// sweep a copy on another lane to carry, so the index stays when the pass starts, and an index of a
// former leader's reads with a stretch of a role's lane open over two copies, where a drain noted
// search progress. It then writes a record of the leader that leads with the same stretch open,
// as another listener's pass under that leader would. In the first row the progress found the
// second copy from the stretch's start, as a former leader that passed over the first copy, damaged
// on its disk, finds it: the pass must not take it, so it reads the stretch itself and its index
// names both copies. In the control row the progress found the first copy, which the stretch bears
// out, so the index names both copies whether or not the pass takes it.
func TestAFormerLeadersSearchProgressDoesNotCloseAStretchOfTheNextLeadersRecord(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name        string
		pastAnother bool
	}{
		{name: "the progress passed over the first copy", pastAnother: true},
		{name: "control: the progress found the first copy"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newKeptDrainRig(t, "former-progress")
			ctx := testwait.Context(t)
			client := rig.harness.client
			other := keptLane{role: rig.role + "-other"}
			_, otherSeq := rig.keep(t, other.role, "the copy the sweep carries")
			_, firstSeq := rig.keep(t, rig.role, "the copy the former leader passed over")
			_, secondSeq := rig.keep(t, rig.role, "the copy after it")
			_, endSeq := rig.keep(t, rig.role+"-end", "the copy the record rests on")
			stream, err := client.StreamID(ctx)
			if err != nil {
				t.Fatalf("read the stream's identity: %v", err)
			}
			leader, err := client.StreamLeader(ctx)
			if err != nil {
				t.Fatalf("read the stream's leader: %v", err)
			}
			read := func(seq uint64) bus.StoredMessage {
				t.Helper()
				stored, err := client.StoredMessageAt(ctx, seq)
				if err != nil {
					t.Fatalf("read the message at %d: %v", seq, err)
				}
				return stored
			}
			otherAt, firstAt, secondAt, end := read(otherSeq), read(firstSeq), read(secondSeq), read(endSeq)
			lane := keptLane{role: rig.role}
			var open keptCopyWalk
			open.openLane(lane, keptOpenRange{from: firstSeq, through: secondSeq})
			rig.cfg.keptIndex.publish(open, 1, endSeq, end.Time, stream, leader)
			progress := firstAt
			if row.pastAnother {
				progress = secondAt
			}
			rig.cfg.keptIndex.noteFound(lane, firstSeq, progress, rig.cfg.keptIndex.view(lane).gen)
			if noted, ok := rig.cfg.keptIndex.foundIn(stream, lane); !ok || len(noted.copies) != 1 || noted.copies[0].seq != progress.Sequence {
				t.Fatalf("UNKNOWN: the index noted the progress %+v (%v), want the copy at %d", noted, ok, progress.Sequence)
			}
			restOnFormerLeader(rig.cfg.keptIndex)
			if err := client.PublishKeptSweepStart(ctx, bus.KeptSweepStart{Stream: stream, Base: 1, Through: endSeq, ThroughAt: end.Time, Leader: leader.Name, LeaderSince: leader.Since, Held: []bus.KeptSweepLane{{
				Subject:     lane.subject(),
				Open:        firstSeq,
				OpenThrough: secondSeq,
			}}}); err != nil {
				t.Fatalf("write the record: %v", err)
			}
			var carried keptCopyWalk
			carried.add(other, walkedKeptCopy{seq: otherSeq, stored: otherAt.Time, window: roleKeepWindow})
			carried.read = walkedKeptCopy{seq: endSeq, stored: end.Time}
			sweep := newKeptRoleSweep()
			sweep.stream, sweep.carried = stream, carried

			sweepAgain(t, rig.cfg, sweep)

			var named []uint64
			for _, walked := range rig.cfg.keptIndex.view(lane).named {
				named = append(named, walked.seq)
			}
			if want := []uint64{firstSeq, secondSeq}; !slices.Equal(named, want) {
				t.Fatalf("the pass's index names role %s's copies at %v, want %v (log:\n%s)", rig.role, named, want, rig.harness.logs.String())
			}
		})
	}
}

// TestARetiredIndexTakesNoSearchProgress opens a stretch of a role's lane in an index, has a pass
// keep the index for the drains while it carries names (forgetFound), then has a drain note
// progress in the stretch, as a drain that read under the former leader and was in flight when the
// pass began would. The index must take no progress until it is published again, and must take it
// after that. The control row notes the progress without the retirement, so the index takes it.
func TestARetiredIndexTakesNoSearchProgress(t *testing.T) {
	t.Parallel()
	lane := keptLane{role: "retired-index"}
	now := time.Now()
	found := bus.StoredMessage{Sequence: 7, Time: now, Subject: lane.subject()}
	publish := func(x *keptLaneIndex) {
		var open keptCopyWalk
		open.openLane(lane, keptOpenRange{from: 5, through: 9})
		x.publish(open, 1, 10, now, "stream", bus.StreamLeader{Name: "a-leader"})
	}
	for _, row := range []struct {
		name    string
		retired bool
	}{
		{name: "the index is kept while the sweep carries names", retired: true},
		{name: "control: the index is not retired"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			x := newKeptLaneIndex()
			publish(x)
			if row.retired {
				x.forgetFound()
			}
			x.noteFound(lane, 5, found, x.view(lane).gen)
			if noted, ok := x.foundIn("stream", lane); ok == row.retired {
				t.Fatalf("the index holds the progress %+v (%v), want it held only where the index is not retired (retired %v)", noted, ok, row.retired)
			}
			if !row.retired {
				return
			}
			publish(x)
			x.noteFound(lane, 5, found, x.view(lane).gen)
			if _, ok := x.foundIn("stream", lane); !ok {
				t.Fatal("once the index was published again it took no progress, want the progress noted")
			}
		})
	}
}

// TestASearchNoteOfAnEarlierIndexIsNotTaken opens a stretch of a role's lane in an index, lets a
// drain read the index, then publishes the index again with the same stretch open, as the next
// leader's pass can, and has the first drain note progress in the stretch, as a drain in flight
// across the publish would. The index must not take the note. In the control row the note carries
// the generation of the index that stands, so the index takes it.
func TestASearchNoteOfAnEarlierIndexIsNotTaken(t *testing.T) {
	t.Parallel()
	lane := keptLane{role: "earlier-index"}
	now := time.Now()
	found := bus.StoredMessage{Sequence: 7, Time: now, Subject: lane.subject()}
	publish := func(x *keptLaneIndex, leader string) {
		var open keptCopyWalk
		open.openLane(lane, keptOpenRange{from: 5, through: 9})
		x.publish(open, 1, 10, now, "stream", bus.StreamLeader{Name: leader})
	}
	for _, row := range []struct {
		name  string
		stale bool
	}{
		{name: "the note was read on the earlier index", stale: true},
		{name: "control: the note was read on the index that stands"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			x := newKeptLaneIndex()
			publish(x, "a-former-leader")
			read := x.view(lane).gen
			publish(x, "the-next-leader")
			gen := x.view(lane).gen
			if gen == read {
				t.Fatalf("UNKNOWN: both publishes read at generation %d, want the second to move it", gen)
			}
			if row.stale {
				gen = read
			}
			x.noteFound(lane, 5, found, gen)
			if noted, ok := x.foundIn("stream", lane); ok == row.stale {
				t.Fatalf("the index holds the progress %+v (%v), want it held only where the note carries the generation that stands (earlier: %v)", noted, ok, row.stale)
			}
		})
	}
}

// TestASearchNoteAcrossARepublishOfTheSameLeadersIndexIsTaken opens a stretch of a role's lane in
// an index, lets a drain read the index, then publishes the index again for the same stream under
// the same leader, as each pass does: it publishes once before it hands the roles over, and once
// more with its state, while the drains it started still read. The drain then notes progress in
// the stretch. Its reads rest on the same leader's disk as the index that stands, so the index must
// take the note and name the copy: where the note is lost, the stretch stays open from its start,
// and a pass does not read a stretch that starts below its read floor. In the control row another
// leader publishes the second time, so the index refuses the note.
func TestASearchNoteAcrossARepublishOfTheSameLeadersIndexIsTaken(t *testing.T) {
	t.Parallel()
	lane := keptLane{role: "republished-index"}
	now := time.Now()
	found := bus.StoredMessage{Sequence: 7, Time: now, Subject: lane.subject()}
	publish := func(x *keptLaneIndex, leader string) {
		var open keptCopyWalk
		open.openLane(lane, keptOpenRange{from: 5, through: 9})
		x.publish(open, 1, 10, now, "stream", bus.StreamLeader{Name: leader, Since: now})
	}
	for _, row := range []struct {
		name, next string
		taken      bool
	}{
		{name: "the same leader publishes again", next: "the-leader", taken: true},
		{name: "control: another leader publishes", next: "the-next-leader"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			x := newKeptLaneIndex()
			publish(x, "the-leader")
			read := x.view(lane).gen
			publish(x, row.next)
			x.noteFound(lane, 5, found, read)
			noted, ok := x.foundIn("stream", lane)
			var named []uint64
			for _, walked := range x.view(lane).named {
				named = append(named, walked.seq)
			}
			if ok != row.taken || slices.Contains(named, found.Sequence) != row.taken {
				t.Fatalf("the index holds the progress %+v (%v) and names %v; want the note taken and the copy at %d named: %v", noted, ok, named, found.Sequence, row.taken)
			}
		})
	}
}

// TestAGivenUpStretchTheSweepProvesHoldsNoCopyWritesNoNotice ends a role's copy, lets a pass with
// no record list the lanes and read the role's head, then removes every message below the message
// the passes read through, as age removes them, so a drain from the lane's cursor starts below the
// stream's first sequence and gives the stretch below it up. The sweep's coverage began below the
// cursor and reaches the stream's first sequence, and the stretch holds filler and another role's
// copies, which the pass's listing, or a second pass's walk, covered, and no copy of the role: the
// drain moves the cursor to below the stream's first sequence with no notice and no count. One
// control row keeps a copy of the role after the passes, inside the stretch, where no pass read;
// the other removes the messages below the cursor before the first pass, so the sweep's coverage
// begins past the cursor. In both the drain stores one notice whose stretch runs from the lane's
// start to below the stream's first sequence, and moves the cursor past it naming that notice: the
// cursor's write lies below the stream's first sequence too, so the drain reads the lane as having no
// cursor, and every stretch below starts at 1.
// Each drain then reads the role's newest copy, which waits, and leaves the cursor there: a
// waiting copy moves no cursor, since another leader may hold a copy before it.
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
			if row.walked {
				fill(20)
				keepEnded(t, client, role+"-other-later", 0)
				sweepAgain(t, cfg, sweep)
			}
			first := sweep.through
			var copied uint64
			if row.copied {
				copied = keepUnended(t, client, role)
				fill(20)
				first = copied + 11
			}
			purge(first)
			newest := keepUnended(t, client, role)
			t.Logf("role %s's ended copy at %d, its cursor at %d; the listing read through %d, the passes through %d; the copy no pass read is at %d; the stream now starts at %d; the newest copy is at %d",
				role, ended, cursorAt, listed, sweep.through, copied, first, newest)
			switch _, at, _, err := client.StreamPosition(ctx); {
			case err != nil || at != first || first <= cursorAt+1:
				t.Fatalf("UNKNOWN: the stream starts at %d (%v), want %d, past the cursor's write at %d", at, err, first, cursorAt)
			case row.walked && first-1 <= listed:
				t.Fatalf("UNKNOWN: the stretch ends at %d, within what the first pass's listing read (through %d), so the walk proves nothing of it", first-1, listed)
			case row.copied && (copied >= first || copied <= sweep.through):
				t.Fatalf("UNKNOWN: the copy at %d lies outside the stretch past what the passes read, %d through %d", copied, sweep.through+1, first-1)
			}

			// The removal took the cursor's write at cursorAt with it, so the drain reads the lane
			// from its start.
			const from = 1
			gaveUp := func() int64 {
				t.Helper()
				return max(counterValue(t, metricsBody(t, harness), "test_role_kept_sweep_floor_gave_up"), 0)
			}
			before := gaveUp()
			if err := drainKeptRole(ctx, cfg, role, cfg.now); err != nil {
				t.Fatalf("drain role %s: %v", role, err)
			}
			notices := givenUpNoticesOf(t, client, role)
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
			atFirst := slices.IndexFunc(cursors, func(c bus.KeptRoleCursor) bool { return c.Kept == first-1 })
			passed := linesIn(harness.logs.String(), keptProvenEmptyLine, map[string]any{"role": role})
			t.Logf("given-up notices %+v; the counter moved by %d; the cursor writes %+v; lines %v", notices, counted, cursors, passed)
			if atFirst < 0 || atFirst != len(cursors)-1 {
				t.Fatalf("the cursor writes are %+v, want the last at %d, below the stream's first sequence: the newest copy at %d waits, and a waiting copy moves no cursor", cursors, first-1, newest)
			}
			if row.copied || row.purgedFirst {
				if len(notices) != 1 || counted != 1 || len(passed) != 0 {
					t.Fatalf("the drain wrote %d notices (%+v), counted %d and logged %d passes with no notice, want one notice, one count and no such line: no evidence covers the stretch from %d (the copy no pass read is at %d)", len(notices), notices, counted, len(passed), from, copied)
				}
				if n := notices[0]; n.From != from || n.Through != first-1 || n.Reason != bus.KeptGivenUpBelowBase || cursors[atFirst].GivenUp != n.MsgID() {
					t.Fatalf("the notice is %+v and the cursor write at its end %+v, want the stretch %d through %d below the stream's first sequence, named by that write", n, cursors[atFirst], from, first-1)
				}
				return
			}
			if len(notices) != 0 || counted != 0 {
				t.Fatalf("the drain wrote %+v and counted %d, want no notice and no count: the sweep proves the stretch %d through %d holds no copy of role %s", notices, counted, from, first-1, role)
			}
			if cursors[atFirst].GivenUp != "" {
				t.Fatalf("the cursor write at %d is %+v, want it naming no notice", first-1, cursors[atFirst])
			}
			if len(passed) != 1 || passed[0]["from"] != float64(from) || passed[0]["through"] != float64(first-1) {
				t.Fatalf("the drain logged %v, want one line naming the stretch %d through %d", passed, from, first-1)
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
			notices := givenUpNoticesOf(t, client, role)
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
			notices := givenUpNoticesOf(t, client, role)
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

// openBlocks gives the blocks closeBlocks closed their permissions back, with the server stopped,
// and waits for client to reconnect once it starts.
func openBlocks(t *testing.T, server *testnats.Server, client *bus.Client, blocks []string) {
	t.Helper()
	server.Stop(t)
	for _, block := range blocks {
		if err := os.Chmod(block, 0o640); err != nil {
			t.Fatalf("give %s its permissions back: %v", block, err)
		}
	}
	server.Start(t)
	testwait.Until(t, "the listener's client to reconnect", func() (string, bool) {
		return client.Connection().Status().String(), client.Connected()
	})
}

// prefixReadsBetween counts the reads of the kept prefix the tap saw that start past after and
// before before.
func (tap *storedReadTap) prefixReadsBetween(after, before uint64) int {
	tap.mu.Lock()
	defer tap.mu.Unlock()
	n := 0
	for _, read := range tap.prefix {
		if read.start > after && read.start < before {
			n++
		}
	}
	return n
}

// startSweepPass starts a pass of sweep, as sweepPassEnded runs it, and returns a channel that
// closes when the pass ends. A pass waits for the drains it starts, and a drain whose read fails on
// an unreadable block gives nothing up and reads again after its pause, so a test whose reads fail
// that way checks what it needs, makes the reads answer, and then waits for the pass.
func startSweepPass(ctx context.Context, cfg listenerDeliveryHandlerConfig, sweep *keptRoleSweep) <-chan struct{} {
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		sweepPassEnded(ctx, cfg, sweep)
	}()
	return ended
}

// awaitFailedReads waits until the tap has seen, past the first since of them, n reads of the kept
// prefix that start past after and before before, or until stop holds. Such a read crosses the
// closed blocks and fails, and the bus sends it once more before it calls the subject unreadable,
// so each counts twice.
func awaitFailedReads(t *testing.T, tap *storedReadTap, after, before uint64, since, n int, stop func() bool) {
	t.Helper()
	testwait.Eventually(t, fmt.Sprintf("%d more reads of the kept prefix from past %d and before %d, which the closed blocks fail", n, after, before), func() bool {
		return tap.prefixReadsBetween(after, before)-since >= 2*n || stop()
	})
}

// TestAFirstPassWithNoRecordGivesUpNoStuckCopyBehindBlocksItCannotRead stores an ended lane in the
// stream's first block, 27 MB of filler, then two stuck copies, one Dispatch's and one a session's,
// in the last block. It closes the filler's blocks and runs the first pass of a listener with no
// recorded state. A read of the kept prefix from past the first block's kept messages fails on the
// first closed block (the control), and no kept message lies between: the pass and its drain read
// the lane from its cursor, however old, with one read that crosses everything stored since, and
// must give nothing up while that read fails: no given-up notice, no copy ended. The drain reads
// again after each pause, and the pass waits for it, so the test checks once the pass's read, the
// drain's and the drain's next have failed. Once the blocks open again, the pass ends, and both
// copies end with no given-up notice.
func TestAFirstPassWithNoRecordGivesUpNoStuckCopyBehindBlocksItCannotRead(t *testing.T) {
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
	closed := blocks[1 : len(blocks)-1]
	server.Stop(t)
	closeBlocks(t, closed)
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
		if stored, err := bustest.NextStored(ctx, client, bus.KeptTopicPrefix+">", before+1); err == nil {
			t.Fatalf("the read of %s> from %d answered %d, want it to fail on a closed block or answer no message there", bus.KeptTopicPrefix, before+1, stored.Sequence)
		}
	})

	tap := tapStoredReads(t, url)
	rig.moveClock(roleKeepWindow + time.Minute)
	ended := startSweepPass(rig.ctx, rig.listeners[0].cfg, rig.listeners[0].sweep)
	expired := func() bool {
		return slices.ContainsFunc(rig.expiryNotices(role), func(n storedNotice) bool { return n.notice.Sequence == stuckNotice.sequence })
	}
	awaitFailedReads(t, tap, before, stuckNotice.sequence, 0, 3, func() bool {
		return len(givenUpNoticesOf(t, client, role)) != 0 || len(rig.deadLetters(sender, stuckLetter.item.EventID)) != 0 || expired()
	})
	if expired() {
		t.Fatalf("while the blocks before the stuck copies cannot be read, the pass and its drain ended Dispatch's copy at %d with an expiry notice, want it left for a read that answers", stuckNotice.sequence)
	}
	if notices := givenUpNoticesOf(t, client, role); len(notices) != 0 {
		t.Fatalf("while the blocks before the stuck copies cannot be read, the pass and its drain stored the given-up notices %+v, want none: both copies are still in the stream", notices)
	}
	if letters := rig.deadLetters(sender, stuckLetter.item.EventID); len(letters) != 0 {
		t.Fatalf("while the blocks before the stuck copies cannot be read, the pass and its drain ended the session's copy (%d dead letters), want it left for a read that answers", len(letters))
	}

	openBlocks(t, server, client, closed)
	testwait.Receive(t, "the pass, once its drain's read answers past the opened blocks", ended)
	sweepAgain(t, rig.listeners[0].cfg, rig.listeners[0].sweep)
	rig.waitDeadLetter(stuckLetter)
	rig.waitPassed(role, stuckLetter.sequence)
	if notices := rig.expiryNotices(role); !slices.ContainsFunc(notices, func(n storedNotice) bool { return n.notice.Sequence == stuckNotice.sequence }) {
		t.Fatalf("role %s's expiry notices are %+v, want one for Dispatch's stuck copy at %d", role, notices, stuckNotice.sequence)
	}
	if notices := givenUpNoticesOf(t, client, role); len(notices) != 0 {
		t.Fatalf("the passes stored the given-up notices %+v, want none", notices)
	}
}

// TestAFirstPassWithNoRecordGivesUpNoStretchBetweenALanesAcknowledgedCopyAndItsStuckCopy keeps a
// copy on a lane in the stream's first block, with the lane's cursor past it, then 27 MB of filler,
// closes the filler's blocks, and keeps a copy no drain ended on the same lane. A read of the lane by
// subject from past the acknowledged copy walks the closed blocks and fails (the control), and so
// does the read of the kept prefix the pass and its drain make from the cursor: no kept message lies
// between. While the blocks are closed, no given-up notice may be stored and the stuck copy may not
// be ended. The drain reads again after each pause, and the pass waits for it, so the test checks
// once three of those reads have failed; once the blocks open again, the pass ends, and the copy
// ends with no notice. In the second row no read decodes the
// lane's cursor at the first pass, so that pass names the lane's copies from the stretch's start,
// its read past the acknowledged copy fails, and its drain, which cannot read the cursor, leaves
// the lane to the role's next claim; the cursor reads at the second pass, which the test checks as
// it checks the first row's.
func TestAFirstPassWithNoRecordGivesUpNoStretchBetweenALanesAcknowledgedCopyAndItsStuckCopy(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a 0000 file")
	}
	for _, row := range []struct {
		name        string
		undecodable bool
	}{
		{name: "the lane's cursor reads"},
		{name: "no read decodes the lane's cursor at the first pass", undecodable: true},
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
			closed := blocks[1 : len(blocks)-1]
			server.Stop(t)
			closeBlocks(t, closed)
			server.Start(t)
			testwait.Until(t, "the listener's client to reconnect", func() (string, bool) {
				return client.Connection().Status().String(), client.Connected()
			})
			stuck := rig.keep(role, listenerCopy(role, sender, "a copy no drain ended, kept long after the lane's acknowledged copy"))

			if stored, err := bustest.NextStored(ctx, client, lane.subject(), acked+1); err == nil {
				t.Fatalf("control: the read of role %s's lane from %d answered %d, want it to fail on a closed block", role, acked+1, stored.Sequence)
			}

			cfg := rig.listeners[0].cfg
			tap := tapStoredReads(t, url)
			rig.moveClock(roleKeepWindow + time.Minute)
			sweep := newKeptRoleSweep()
			gaveUp := func() bool {
				return len(givenUpNoticesOf(t, client, role)) != 0 || len(rig.deadLetters(sender, stuck.item.EventID)) != 0
			}
			since := 0
			if row.undecodable {
				sweepAgain(t, cfg, sweep)
				// The tap sees the first pass's reads after the pass has ended, so the test waits for
				// its one failed read before it counts on from there.
				awaitFailedReads(t, tap, cursorAt, stuck.sequence, 0, 1, gaveUp)
				since = tap.prefixReadsBetween(cursorAt, stuck.sequence)
				writeCursor(t, client, role, bus.KeptRoleCursor{Kept: acked}, cursorAt)
			}
			ended := startSweepPass(ctx, cfg, sweep)
			awaitFailedReads(t, tap, cursorAt, stuck.sequence, since, 3, gaveUp)
			if notices := givenUpNoticesOf(t, client, role); len(notices) != 0 {
				t.Fatalf("while the blocks before the stuck copy cannot be read, the passes and their drains stored the given-up notices %+v, want none: the stretch they cannot read may hold a copy", notices)
			}
			if letters := rig.deadLetters(sender, stuck.item.EventID); len(letters) != 0 {
				t.Fatalf("while the blocks before the stuck copy cannot be read, the passes and their drains ended it (%d dead letters), want it left for a read that answers", len(letters))
			}

			openBlocks(t, server, client, closed)
			testwait.Receive(t, "the pass, once its drain's read answers past the opened blocks", ended)
			sweepAgain(t, cfg, sweep)
			rig.waitDeadLetter(stuck)
			if notices := givenUpNoticesOf(t, client, role); len(notices) != 0 {
				t.Fatalf("the passes stored the given-up notices %+v, want none", notices)
			}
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
