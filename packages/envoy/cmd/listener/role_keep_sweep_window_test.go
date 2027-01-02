package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	sweepWalkedSeries  = "test_role_kept_sweep_walked"
	sweepPassesSeries  = "test_role_kept_sweep_passes"
	sweepHoldAgeSeries = "test_role_kept_sweep_hold_age"
	sweepHeldBackLine  = "listener kept role sweep's walk is held back at a copy two hours old or older"
)

const sweepOtherLeaderLine = "listener kept role sweep's state rests on the reads of another leader of the stream, so it walks every kept copy again: a leader passes over a message that is damaged on its own disk"

func keepEnded(t *testing.T, client *bus.Client, role string, expected uint64) uint64 {
	t.Helper()
	return writeCursor(t, client, role, bus.KeptRoleCursor{Kept: keepUnended(t, client, role)}, expected)
}

func keepUnended(t *testing.T, client *bus.Client, role string) uint64 {
	t.Helper()
	return keepUnendedOn(t, client, keptLane{role: role})
}

func keepUnendedOn(t *testing.T, client *bus.Client, lane keptLane) uint64 {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	item := listenerCopy(lane.role, "", "a copy kept on the role's lane")
	ack, err := client.PublishStoredAckKeptFor(ctx, lane.subject(), item, bus.KeptMsgID(bus.MsgIDKey(item).String(), lane.role), bus.KeepFor(lane.keepFor, item.DedupeKey))
	if err != nil {
		t.Fatalf("keep a copy on role %s's lane %s: %v", lane.role, lane.subject(), err)
	}
	return ack.Sequence
}

func writeCursor(t *testing.T, client *bus.Client, role string, cursor bus.KeptRoleCursor, expected uint64) uint64 {
	t.Helper()
	return writeCursorOn(t, client, keptLane{role: role}, cursor, expected)
}

func writeCursorOn(t *testing.T, client *bus.Client, lane keptLane, cursor bus.KeptRoleCursor, expected uint64) uint64 {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	body, err := json.Marshal(cursor)
	if err != nil {
		t.Fatal(err)
	}
	seq, err := client.PublishCursorAt(ctx, lane.cursorSubject(), body, expected)
	if err != nil {
		t.Fatalf("write role %s's drain cursor %+v on %s over the one at %d: %v", lane.role, cursor, lane.cursorSubject(), expected, err)
	}
	return seq
}

func readableLaneHead(t *testing.T, client *bus.Client, role string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	unreadable, err := client.LastStoredMessage(ctx, bus.KeptRoleCursorSubject(role))
	if err != nil {
		t.Fatalf("read role %s's cursor no read can decode: %v", role, err)
	}
	writeCursor(t, client, role, bus.KeptRoleCursor{}, unreadable.Sequence)
}

func TestASweepPassWalksOnlyTheKeptCopiesNoPassOfItsLoopFinished(t *testing.T) {
	t.Parallel()
	const lanes, fresh = 500, 5
	harness := newListenerDeliveryHarness(t)
	cfg := harness.config
	cfg.keptPassReadsMax = 2 * lanes
	roles := make([]string, lanes)
	cursors := make(map[string]uint64, lanes)
	for i := range roles {
		roles[i] = "sweep-window-" + strconv.Itoa(i)
		cursors[roles[i]] = keepEnded(t, harness.client, roles[i], 0)
	}
	wire := watchTakeoverWire(t, testnats.URL(t))
	sweep := newKeptRoleSweep()
	pass := func() takeoverReads {
		t.Helper()
		sweepAgain(t, cfg, sweep)
		return wire.count(cfg.client)
	}
	headsOf := func(reads takeoverReads, named []string) int {
		total := 0
		for _, role := range named {
			total += reads.heads[role]
		}
		return total
	}
	// numbered is the pass's reads of one message by its sequence alone. A read by store time, as of
	// the floor's time bound, names no sequence and is left out.
	numbered := func(reads takeoverReads) []uint64 {
		return slices.DeleteFunc(slices.Clone(reads.sequences), func(seq uint64) bool { return seq == 0 })
	}

	first := pass()
	t.Logf("the first pass over %d ended lanes sent %d walk reads and %d head and cursor reads", lanes, first.walks, headsOf(first, roles))
	for _, role := range roles {
		if first.heads[role] != 2 {
			t.Fatalf("the first pass read role %s's lane head and cursor %d times, want each of the two once: %d lanes' heads read in all", role, first.heads[role], len(first.heads))
		}
	}
	for _, role := range roles[:fresh] {
		cursors[role] = keepEnded(t, harness.client, role, cursors[role])
	}
	through, end := sweep.mark.Sequence, streamLastSeq(t, harness.client)
	second := pass()
	freshHeads, otherHeads := headsOf(second, roles[:fresh]), headsOf(second, roles[fresh:])
	t.Logf("the pass after %d lanes took one more ended copy each sent %d bound reads, %d kept-prefix reads, %d head and cursor reads of those lanes and %d of the other %d", fresh, second.walkBounds, second.walks, freshHeads, otherHeads, lanes-fresh)
	var want []uint64
	for seq := through + 1; seq <= end; seq++ {
		want = append(want, seq)
	}
	if starts := searchesOf(second.nexts, bus.KeptTopicPrefix+">"); second.walkBounds != 1 || second.walks != 2*fresh+1 || len(want) != 2*fresh+1 || !slices.Equal(starts, want) || second.readBacks != 2 || !slices.Equal(numbered(second), []uint64{through, end}) || otherHeads != 0 {
		t.Fatalf("the pass sent %d bound reads, %d kept-prefix reads from %v, %d exact reads at %v and %d head and cursor reads of the %d other lanes; want one bound read, %d kept-prefix reads from %v (each fresh lane's copy and the cursor its end wrote, and the state the first pass recorded, all stored since the last pass read through), two exact reads, at %d and %d (the message the last pass read through and the message this pass reads through; the sweep holds no copy, so it reads back nothing else) and no other lane reads",
			second.walkBounds, second.walks, starts, second.readBacks, numbered(second), otherHeads, lanes-fresh, 2*fresh+1, want, through, end)
	}
	if second.leaders != 0 {
		t.Fatalf("the pass asked %d times who leads the stream, want none: the answer that lists the newest kept message says it", second.leaders)
	}
	if first.readBacks != 1 || !slices.Equal(numbered(first), []uint64{through}) {
		t.Fatalf("the first pass sent %d exact reads, at %v, want one, of the message its walk reads through, at %d: it had no start to read back", first.readBacks, numbered(first), through)
	}
	if freshHeads < 2*fresh {
		t.Fatalf("the pass after %d lanes took one more copy each read those lanes' heads and cursors %d times, want each lane's head and cursor at least once (%d)", fresh, freshHeads, 2*fresh)
	}
}

func TestNoReadOfASweepPassCrossesAKeptMessage(t *testing.T) {
	t.Parallel()
	const between = 20
	harness := newListenerDeliveryHarness(t)
	rare := keptLane{role: "sweep-rare-lane", keepFor: 30 * time.Minute}
	first := keepUnendedOn(t, harness.client, rare)
	for i := range between {
		keepEnded(t, harness.client, "sweep-common-lane-"+strconv.Itoa(i), 0)
	}
	keepUnendedOn(t, harness.client, rare)
	kept, err := readStored(testwait.Context(t), harness.client, bus.KeptTopicPrefix+">")
	if err != nil || len(kept) != 2*between+2 {
		t.Fatalf("the stream holds %d kept messages (%v), want the %d copies of the common lanes with their cursors and the two copies of %s", len(kept), err, between, rare.subject())
	}
	wire := watchTakeoverWire(t, testnats.URL(t))
	sweep := newKeptRoleSweep()
	for pass := 1; pass <= 2; pass++ {
		sweepAgain(t, harness.config, sweep)
		reads := wire.count(harness.client).nexts
		if len(reads) == 0 {
			t.Fatalf("pass %d sent no read by subject, so nothing was checked", pass)
		}
		for _, read := range reads {
			next := slices.IndexFunc(kept, func(stored bus.StoredMessage) bool { return stored.Sequence >= read.seq })
			if next >= 0 && !bus.SubjectContains(read.filter, kept[next].Subject) {
				t.Errorf("pass %d read %s from %d, across the kept message at %d on %s; want each read to end at the next kept message, since the server loads every block up to a read's match with the stream locked", pass, read.filter, read.seq, kept[next].Sequence, kept[next].Subject)
			}
		}
		if walked := counterValue(t, metricsBody(t, harness), sweepWalkedSeries); walked != int64(pass*(between+2)) {
			t.Errorf("%s is %d after pass %d, want %d: each pass finds all %d copies from the held one on", sweepWalkedSeries, walked, pass, pass*(between+2), between+2)
		}
		if sweep.from != first {
			t.Errorf("after pass %d the next walk starts at %d, want %d, the first copy of %s, which waits", pass, sweep.from, first, rare.subject())
		}
	}
}

func TestASweptHandoverReadsItsLaneFromTheFirstCopyTheWalkFoundPastItsCursor(t *testing.T) {
	t.Parallel()
	rig := newHourRig(t)
	const role, sender = "sweep-start", "ses_sweep_start_sender"
	cfg := rig.listeners[0].cfg
	keepEnded(t, rig.client(), role, 0)
	for i := range 5 {
		keepEnded(t, rig.client(), "sweep-start-between-"+strconv.Itoa(i), 0)
	}
	quiet := rig.keep(role, outboxCopy(role, sender, "a copy that waits behind an ended one and wakes no role"))
	keepEnded(t, rig.client(), "sweep-start-after-quiet", 0)
	waiting := rig.keep(role, listenerCopy(role, sender, "the lane's next copy, behind another lane's"))
	keepEnded(t, rig.client(), "sweep-start-after-waiting", 0)
	last := rig.keep(role, listenerCopy(role, sender, "the lane's last copy, behind another lane's"))
	wire := watchTakeoverWire(t, rig.uri)
	sweep := newKeptRoleSweep()
	for pass := 1; pass <= 3; pass++ {
		if pass == 3 {
			rig.moveClock(roleKeepWindow + time.Minute)
		}
		sweepAgain(t, cfg, sweep)
		reads, sent := map[nextRead]int{}, wire.count(cfg.client)
		for _, read := range sent.nexts {
			reads[read]++
			if read.filter == bus.KeptRoleSubject(role) {
				t.Errorf("pass %d searched %s from %d, want no search of the lane: the server loads every block from a read's start to its match with the stream locked, though the subject is exact", pass, read.filter, read.seq)
			}
		}
		for read, sent := range reads {
			if read.seq < quiet.sequence && (pass > 1 || sent > 1) {
				t.Errorf("pass %d read %s from %d %d times, want only the first pass's walk to read before the first copy that waits, at %d", pass, read.filter, read.seq, sent, quiet.sequence)
			}
		}
		if walked := reads[nextRead{seq: quiet.sequence, filter: bus.KeptTopicPrefix + ">"}]; walked < 1 || !slices.Contains(sent.sequences, quiet.sequence) {
			t.Fatalf("pass %d walked to the first copy that waits, at %d, %d times and read the messages at %v, want the walk's read and a handover's", pass, quiet.sequence, walked, sent.sequences)
		}
	}
	rig.waitDeadLetter(waiting)
	rig.waitDeadLetter(last)
	rig.waitPassed(role, last.sequence)
}

func TestASweepWhoseWalkStopsPartWayHandsOverEachCopyItDidNotRead(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		read uint64
	}{
		{name: "the walk stops before the first copy past the cursor"},
		{name: "the walk stops after the first copy past the cursor", read: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			reads := bustest.StartUnreadableReads(t, testnats.URL(t))
			rig := newHourRigOn(t, reads.URL())
			const role, sender = "sweep-cut-walk", "ses_sweep_cut_walk_sender"
			listener := rig.listeners[0]
			cursor := keepEnded(t, rig.client(), role, 0)
			first := rig.keep(role, listenerCopy(role, sender, "the first copy past the cursor"))
			second := rig.keep(role, listenerCopy(role, sender, "the second copy past the cursor"))
			if first.sequence != cursor+1 || second.sequence != cursor+2 {
				t.Fatalf("the cursor is at %d and the copies past it at %d and %d, want the three in a row", cursor, first.sequence, second.sequence)
			}
			rig.moveClock(roleKeepWindow + time.Minute)
			var stop sync.Once
			reads.Before(func(read bustest.StoredRead) {
				if read.Kind == bustest.NextRead && read.Subject == bus.KeptTopicPrefix+">" && read.Seq == cursor+row.read {
					stop.Do(func() { reads.Fail(bustest.NextRead, read.Subject, 2) })
				}
			})
			before := len(reads.Reads())
			sweep := newKeptRoleSweep()
			sweepAgain(t, listener.cfg, sweep)
			if stopped := linesIn(listener.harness.logs.String(), sweepWalkFailedLine, nil); len(stopped) != 1 || stopped[0]["read"] != float64(1+row.read) {
				t.Fatalf("the pass logged %v, want one walk that failed after it read %d copies", stopped, 1+row.read)
			}
			if sweep.from != 0 {
				t.Errorf("the failed walk moved the next walk's start to %d, want the original start", sweep.from)
			}
			var starts []uint64
			for _, read := range reads.Reads()[before:] {
				switch {
				case read.Unread:
					starts = nil
				case read.Kind == bustest.NextRead && (read.Subject == bus.KeptRoleSubject(role) || read.Subject == bus.KeptTopicPrefix+">"):
					starts = append(starts, read.Seq)
				}
			}
			if unread := first.sequence + row.read; len(starts) == 0 || starts[0] > unread {
				t.Fatalf("the handover searched from %v, want its first search to start at or before %d, the first copy that the walk did not read", starts, unread)
			}
			rig.waitDeadLetter(first)
			rig.waitDeadLetter(second)
			rig.waitPassed(role, second.sequence)
		})
	}
}

func TestASweepUnderAnotherLeaderWalksFromTheStreamsStartUntilAPassEnds(t *testing.T) {
	t.Parallel()
	reads, harness := unreadableHarness(t)
	keepEnded(t, harness.client, "sweep-leader-ended", 0)
	sweep := newKeptRoleSweep()
	sweepAgain(t, harness.config, sweep)
	start := sweep.from
	if start == 0 {
		t.Fatal("the first pass left its start at the stream's, so this test shows no start that goes back")
	}
	led := sweep.leader
	sweep.leader = bus.StreamLeader{Name: "another"}
	reads.Fail(bustest.NextRead, bus.KeptTopicPrefix+">", 2)
	sweepAgain(t, harness.config, sweep)
	if sweep.from != 0 || !sweep.leader.Is(led) {
		t.Fatalf("a pass under another leader whose walk failed left the start at %d under %+v, want 0 under %+v: the next pass reads what the one before %d skipped", sweep.from, sweep.leader, led, start)
	}
	before := len(reads.Reads())
	sweepAgain(t, harness.config, sweep)
	if walked := reads.Reads()[before:]; !slices.ContainsFunc(walked, func(read bustest.StoredRead) bool {
		return read.Kind == bustest.NextRead && read.Subject == bus.KeptTopicPrefix+">" && read.Seq == 0
	}) {
		t.Errorf("the next pass read %+v, want a walk from the stream's start", walked)
	}
	if sweep.from != start {
		t.Fatalf("the pass that ended left the start at %d, want %d", sweep.from, start)
	}
	reads.Fail(bustest.LastRead, bus.KeptTopicPrefix+">", -1)
	sweepAgain(t, harness.config, sweep)
	if sweep.from != start {
		t.Errorf("a pass that could not read the newest kept message moved the start from %d to %d: it learned of no other leader", start, sweep.from)
	}
}

func TestASweepPassUnderAnotherLeaderDropsTheStateItsFormerLeadersReadsLeft(t *testing.T) {
	t.Parallel()
	reads, harness := unreadableHarness(t)
	keepEnded(t, harness.client, "sweep-leader-ended", 0)
	sweep := newKeptRoleSweep()
	sweepAgain(t, harness.config, sweep)
	through := sweep.mark.Sequence
	if through == 0 {
		t.Fatal("the first pass read through nothing, so this test shows no state that goes")
	}
	led := sweep.leader
	sweepAgain(t, harness.config, sweep)
	if relisted := linesIn(harness.logs.String(), sweepOtherLeaderLine, nil); len(relisted) != 0 {
		t.Fatalf("control: a pass under the leader the state rests on logged %v, want its state kept", relisted)
	}
	sweep.leader = bus.StreamLeader{Name: "another"}
	sweepAgain(t, harness.config, sweep)
	if relisted := linesIn(harness.logs.String(), sweepOtherLeaderLine, nil); len(relisted) != 1 {
		t.Fatalf("a pass whose state rests on another leader's reads logged %v, want the state dropped once: a leader passes over a message that is damaged on its own disk", relisted)
	}
	if !sweep.leader.Is(led) || sweep.mark.Sequence < through {
		t.Fatalf("the pass under another leader left the state through %d under %+v, want at least %d under %+v", sweep.mark.Sequence, sweep.leader, through, led)
	}
	held := sweep.mark.Sequence
	// Where the newest kept message does not answer, the pass reads the message at the stream's last
	// sequence, under the leader the stream's count names (keptWalkEnd, as main's sweep does): it
	// learns of no leader only where that read fails too.
	reads.Fail(bustest.LastRead, bus.KeptTopicPrefix+">", -1)
	reads.FailAt(streamLastSeq(t, harness.client), -1)
	sweep.leader = bus.StreamLeader{Name: "another"}
	sweepAgain(t, harness.config, sweep)
	if sweep.mark.Sequence != held || sweep.leader.Is(led) {
		t.Errorf("a pass that could not read the newest kept message left the state through %d under %+v, want it through %d under the leader it held: it learned of no other leader", sweep.mark.Sequence, sweep.leader, held)
	}
}

func TestAWalkedCopyStartsAReadOnlyWhileTheStreamHoldsItWithItsStoredTime(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	lane := keptLane{role: "sweep-start-history"}
	first := keepUnendedOn(t, harness.client, lane)
	second := keepUnendedOn(t, harness.client, lane)
	ctx := testwait.Context(t)
	stands, err := harness.client.NextStoredMessage(ctx, lane.subject(), second)
	if err != nil {
		t.Fatal(err)
	}
	leader, err := harness.client.StreamLeader(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name   string
		walked bus.KeptPosition
		want   uint64
	}{
		{"the walked copy stands", bus.KeptPosition{Sequence: second, Stored: stands.Time}, second},
		{"another message stands at its sequence", bus.KeptPosition{Sequence: second, Stored: stands.Time.Add(-time.Hour)}, first},
		{"no message stands at its sequence", bus.KeptPosition{Sequence: second + 1, Stored: stands.Time}, first},
	} {
		harness.config.roleKeepDrains.walks.walks = []*keptCopyWalk{{
			lanes:  map[string]map[time.Duration][]walkedKeptCopy{lane.role: {0: {{KeptPosition: row.walked}}}},
			end:    bus.KeptPosition{Sequence: second, Stored: stands.Time},
			leader: leader,
		}}
		got, _, err := nextKeptCopyOn(ctx, harness.config, lane, 0, bus.KeptSearch{})
		if err != nil || got.Sequence != row.want {
			t.Errorf("%s: the read of the lane from its start answered the copy at %d (%v), want the one at %d", row.name, got.Sequence, err, row.want)
		}
	}
}

func TestAWalkedCopyTheLeaderCannotServeIsNotPassedOver(t *testing.T) {
	t.Parallel()
	reads, harness := unreadableHarness(t)
	lane := keptLane{role: "sweep-start-unread"}
	first := keepUnendedOn(t, harness.client, lane)
	second := keepUnendedOn(t, harness.client, lane)
	ctx := testwait.Context(t)
	if walk := finishKeptWalk(t, harness.config); walk.copies != 2 {
		t.Fatalf("the sweep's walk read %d copies, want the two of role %s", walk.copies, lane.role)
	}
	reads.FailAt(first, -1)
	if got, _, err := nextKeptCopyOn(ctx, harness.config, lane, 0, bus.KeptSearch{}); !errors.Is(err, bus.ErrUnreadableSubject) {
		t.Fatalf("with the copy at %d unreadable the lane's next copy is at %d (%v), want bus.ErrUnreadableSubject: a drain that goes on to the one at %d ends the first unread", first, got.Sequence, err, second)
	}
	reads.Heal()
	if got, _, err := nextKeptCopyOn(ctx, harness.config, lane, 0, bus.KeptSearch{}); err != nil || got.Sequence != first {
		t.Fatalf("once the copy at %d reads again the lane's next copy is at %d (%v), want it", first, got.Sequence, err)
	}
}

func TestAWalkWhoseEndCannotBeReadHoldsNoDrainBack(t *testing.T) {
	t.Parallel()
	reads, harness := unreadableHarness(t)
	waiting, drained := keptLane{role: "walk-end-waiting"}, keptLane{role: "walk-end-drained"}
	first := keepUnendedOn(t, harness.client, waiting)
	finished := keepUnendedOn(t, harness.client, drained)
	keepUnended(t, harness.client, "walk-end-unread")
	ctx := testwait.Context(t)
	walk := finishKeptWalk(t, harness.config)
	if walk.copies != 3 {
		t.Fatalf("the sweep's walk read %d copies, want one on each of three roles' lanes", walk.copies)
	}
	end := walk.end
	later := keepUnendedOn(t, harness.client, drained)
	reads.FailAt(end.Sequence, -1)
	for _, row := range []struct {
		name     string
		lane     keptLane
		after    uint64
		searched bus.KeptSearch
		want     uint64
	}{
		{name: "a copy the walk found", lane: waiting, want: first},
		{name: "a copy kept since the walk", lane: drained, after: finished, want: later},
		{name: "a search that already rests on the walk's end", lane: drained, after: finished,
			searched: bus.KeptSearch{After: finished, Through: end.Sequence, Witness: end, Leader: walk.leader}, want: later},
	} {
		got, _, err := nextKeptCopyOn(ctx, harness.config, row.lane, row.after, row.searched)
		if err != nil || got.Sequence != row.want {
			t.Errorf("%s: with another role's message at %d unreadable the lane's next copy is at %d (%v), want the one at %d", row.name, end.Sequence, got.Sequence, err, row.want)
		}
	}
}

func TestASweepWhoseStartRestsOnAnUnreadableMessageWalksEveryKeptCopy(t *testing.T) {
	t.Parallel()
	reads, harness := unreadableHarness(t)
	keepEnded(t, harness.client, "sweep-mark-unread", 0)
	sweep := newKeptRoleSweep()
	sweepAgain(t, harness.config, sweep)
	from, mark := sweep.from, sweep.mark
	if from == 0 || mark.Sequence == 0 {
		t.Fatalf("the first pass left the start at %d, resting on the message at %d, want both past the ended copy", from, mark.Sequence)
	}
	waiting := keepUnended(t, harness.client, "sweep-mark-waiting")
	end := keepEnded(t, harness.client, "sweep-mark-end", 0)

	sweepFromTheStart := func(when string) {
		t.Helper()
		before := len(reads.Reads())
		sweepAgain(t, harness.config, sweep)
		sent := reads.Reads()[before:]
		walked := slices.IndexFunc(sent, func(read bustest.StoredRead) bool {
			return read.Kind == bustest.NextRead && read.Subject == bus.KeptTopicPrefix+">"
		})
		if walked < 0 || sent[walked].Seq > 1 {
			t.Errorf("%s the pass did not walk the kept copies from the stream's start: %+v", when, sent)
		}
	}

	reads.FailAt(mark.Sequence, -1)
	reads.FailAt(end, -1)
	sweepFromTheStart("with its start resting on an unreadable message")
	if sweep.from != 0 || sweep.mark != (bus.KeptPosition{}) {
		t.Errorf("a pass that could not read back the message its walk ended at, at %d, left the start at %d, resting on %d, want 0, resting on none", end, sweep.from, sweep.mark.Sequence)
	}

	reads.Heal()
	sweepFromTheStart("after a pass that dropped its start and did not end")
	if sweep.from != waiting || sweep.mark.Sequence != end {
		t.Errorf("the first pass to end left the start at %d, resting on %d, want the waiting copy at %d and the message at %d", sweep.from, sweep.mark.Sequence, waiting, end)
	}
}

func TestASweepWhoseStartRestsOnAnUnreadableMessageEndsAtTheNewestItWasTold(t *testing.T) {
	t.Parallel()
	var newest atomic.Uint64
	reads := bustest.StartUnreadableReads(t, startFormerLeader(t, &newest))
	harness := newListenerDeliveryHarnessOn(t, setupPublishTestClientOn(t, reads.URL()))
	waiting := keepUnended(t, harness.client, "sweep-mark-unread-waiting")
	keepEnded(t, harness.client, "sweep-mark-unread-end", 0)
	sweep := newKeptRoleSweep()
	sweepAgain(t, harness.config, sweep)
	mark := sweep.mark.Sequence
	if mark <= waiting {
		t.Fatalf("the first pass rests its start on the message at %d, want one past the waiting copy at %d", mark, waiting)
	}

	reads.FailAt(mark, -1)
	newest.Store(waiting)
	sweepAgain(t, harness.config, sweep)

	if sweep.from != waiting || sweep.mark.Sequence != waiting {
		t.Errorf("a pass told that the message at %d is the newest left the start at %d, resting on %d, want both there: the message at %d, which no server can read, bounds no walk", waiting, sweep.from, sweep.mark.Sequence, mark)
	}
}

func TestASweptHandoverWhoseCursorWentBackReadsFromThatCursor(t *testing.T) {
	t.Parallel()
	rig := newHourRig(t)
	const role, sender = "sweep-start-went-back", "ses_sweep_start_went_back_sender"
	cfg, lane := rig.listeners[0].cfg, keptLane{role: role}
	first := rig.keep(role, listenerCopy(role, sender, "a copy whose end the cursor lost"))
	judged := writeCursor(t, rig.client(), role, bus.KeptRoleCursor{Kept: first.sequence}, 0)
	second := rig.keep(role, listenerCopy(role, sender, "the copy the sweep found past the cursor"))
	ctx := testwait.Context(t)
	if walk := finishKeptWalk(t, cfg); walk.copies != 2 {
		t.Fatalf("the sweep's walk read %d copies, want the two of role %s", walk.copies, role)
	}
	writeCursor(t, rig.client(), role, bus.KeptRoleCursor{}, judged)
	rig.moveClock(roleKeepWindow + time.Minute)
	release, free := cfg.roleKeepDrains.tryHold(role)
	if !free {
		t.Fatalf("role %s's guard is held before the handover took it", role)
	}
	handOverSweptRole(ctx, cfg, role, nil, []keptLane{lane}, release)
	for _, kept := range []laneCopy{first, second} {
		if letters := rig.deadLetters(sender, kept.item.EventID); len(letters) != 1 {
			t.Errorf("the handover left %d dead letters for the copy at %d, want one: the cursor went back before it, so its walk must read it", len(letters), kept.sequence)
		}
	}
}

func TestALaneWhoseHeadReadFailedIsReadByTheNextPass(t *testing.T) {
	t.Parallel()
	rig := newHourRig(t)
	const (
		role   = "sweep-unread-head"
		sender = "ses_sweep_unread_head_sender"
	)
	cfg := rig.listeners[0].cfg
	held := rig.keep(role, listenerCopy(role, sender, "a copy whose lane's cursor no read could decode"))
	unreadableLaneHead(t, rig.client(), role)
	sweep := newKeptRoleSweep()
	sweepAgain(t, cfg, sweep)
	if letters := rig.deadLetters(sender, held.item.EventID); len(letters) != 0 {
		t.Fatalf("the pass that could not read the lane's head stored dead letters %+v, want none: the copy's hour has not ended", letters)
	}

	readableLaneHead(t, rig.client(), role)
	rig.moveClock(roleKeepWindow + time.Minute)
	sweepAgain(t, cfg, sweep)
	rig.waitDeadLetter(held)
	rig.waitPassed(role, held.sequence)
}

func TestALanePassedOverForARunningHandoverIsReadByTheNextPass(t *testing.T) {
	t.Parallel()
	rig := newHourRig(t)
	const (
		role   = "sweep-passed-over"
		sender = "ses_sweep_passed_over_sender"
	)
	cfg := rig.listeners[0].cfg
	held := rig.keep(role, listenerCopy(role, sender, "a copy whose role's handover was running"))
	release, free := cfg.roleKeepDrains.tryHold(role)
	if !free {
		t.Fatalf("role %s's guard is held before the row took it", role)
	}
	sweep := newKeptRoleSweep()
	sweepAgain(t, cfg, sweep)
	release()
	if cursor := rig.cursor(role); cursor.Kept >= held.sequence {
		t.Fatalf("role %s's cursor is %+v after a pass that passed the role over, want it short of the copy at %d", role, cursor, held.sequence)
	}

	rig.moveClock(roleKeepWindow + time.Minute)
	sweepAgain(t, cfg, sweep)
	rig.waitDeadLetter(held)
	rig.waitPassed(role, held.sequence)
}

func TestANewListenersFirstSweepPassEndsACopyWhoseHourEndedHoursBefore(t *testing.T) {
	t.Parallel()
	rig := newHourRig(t)
	const (
		role   = "sweep-first-pass"
		sender = "ses_sweep_first_pass_sender"
	)
	held := rig.keep(role, listenerCopy(role, sender, "a copy kept hours before this listener started"))
	for i := range 3 {
		keepEnded(t, rig.client(), "sweep-first-pass-later-"+strconv.Itoa(i), 0)
	}
	rig.moveClock(3 * time.Hour)
	ctx, cancel := context.WithCancel(context.Background())
	done := startSweepingWalks(ctx, rig.listeners[0].cfg, hourSweepInterval, 0)
	t.Cleanup(func() {
		cancel()
		<-done
	})
	rig.waitPassed(role, held.sequence)
	rig.waitReported(role, hourDropLine, 1)
	if stale := rig.count(hourExpiredStale); stale != 1 {
		t.Fatalf("%s is %d, want the one copy, dropped as stale", hourExpiredStale, stale)
	}
}

func TestATakenRolesWaitingCopyGetsItsDeadLetterFromTheSweepOnceTheRecordFinishes(t *testing.T) {
	t.Parallel()
	rig := newHourRig(t)
	const (
		role     = "sweep-taken"
		sender   = "ses_sweep_taken_sender"
		previous = "ses_sweep_taken_previous"
	)
	cfg := rig.listeners[0].cfg
	held := rig.keep(role, listenerCopy(role, sender, "a copy kept while the role was being taken"))
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	ack, err := rig.client().PublishStoredAck(ctx, contracts.LegacyAgentSubject(previous), listenerTestEnvelope(contracts.LegacyAgentSubject(previous), "to-the-session-"+id.New()), "")
	if err != nil {
		t.Fatalf("store a message to %s: %v", previous, err)
	}
	record := bus.TakeoverRecord{Role: role, Previous: previous, ClaimedAt: rig.now().UnixMilli(), Next: ack.Sequence + 1}
	if err := rig.client().WriteTakeoverRecord(ctx, bus.TakeoverSubject(role, previous, id.New()), record); err != nil {
		t.Fatalf("write the takeover record of %s from %s: %v", role, previous, err)
	}
	sweep := newKeptRoleSweep()
	sweepAgain(t, cfg, sweep)
	records, err := rig.client().TakeoverRecords(ctx, role)
	if err != nil || len(records) != 1 || records[0].Record.Finished {
		t.Fatalf("the takeover records of %s after the first pass are %+v (%v), want the one record, not finished", role, records, err)
	}
	if cursor := rig.cursor(role); cursor.Kept >= held.sequence {
		t.Fatalf("role %s's cursor is %+v after the first pass, want it short of the copy at %d, which waits inside its hour", role, cursor, held.sequence)
	}

	finished := records[0].Record
	finished.Finished = true
	if _, err := rig.client().WriteTakeoverRecordAt(ctx, records[0], finished); err != nil {
		t.Fatalf("finish the takeover record of %s: %v", role, err)
	}
	sweepAgain(t, cfg, sweep)
	rig.moveClock(roleKeepWindow + time.Minute)
	sweepAgain(t, cfg, sweep)
	rig.waitDeadLetter(held)
	rig.waitPassed(role, held.sequence)
}

func recreateStream(t *testing.T, client *bus.Client, sameIdentity bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	before, err := client.StreamID(ctx)
	if err != nil {
		t.Fatalf("read the notification stream's identity: %v", err)
	}
	js := client.JS()
	if err := js.DeleteStream(bus.Stream); err != nil {
		t.Fatalf("delete the notification stream: %v", err)
	}
	setupPublishTestClient(t)
	if sameIdentity {
		info, err := js.StreamInfo(bus.Stream)
		if err != nil {
			t.Fatalf("read the notification stream created again: %v", err)
		}
		restored := info.Config
		restored.Metadata = maps.Clone(info.Config.Metadata)
		restored.Metadata[bus.StreamIDMetadataKey] = before
		if _, err := js.UpdateStream(&restored); err != nil {
			t.Fatalf("give the stream created again its identity %s: %v", before, err)
		}
	}
	waitFor(t, "the notification stream created again read under its identity", func() bool {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		after, err := client.StreamID(ctx)
		if err != nil || (after == before) != sameIdentity {
			return false
		}
		return !sameIdentity || streamLastSeq(t, client) < 10
	})
}

func keepOnNewStream(t *testing.T, rig *hourRig, role, sender, summary string) laneCopy {
	t.Helper()
	item := listenerCopy(role, sender, summary)
	waitFor(t, "a copy kept on the stream created again", func() bool {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, err := rig.client().PublishStoredAck(ctx, bus.KeptRoleSubject(role), item, bus.KeptMsgID(bus.MsgIDKey(item).String(), role))
		return err == nil
	})
	return rig.copyOf(role, item.EventID)
}

func streamLastSeq(t *testing.T, client *bus.Client) uint64 {
	t.Helper()
	info, err := client.JS().StreamInfo(bus.Stream)
	if err != nil {
		t.Fatalf("read the notification stream: %v", err)
	}
	return info.State.LastSeq
}

func TestAStreamWhoseSequencesWentBackUnderARunningSweepIsWalkedFromItsFirstCopy(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		sameIdentity bool
		grown        bool
	}{
		{name: "created again under a new identity", grown: true},
		{name: "restored under its identity", sameIdentity: true},
		{name: "restored under its identity and grown past the walk start", sameIdentity: true, grown: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newHourRig(t)
			const (
				role   = "sweep-went-back"
				sender = "ses_sweep_went_back_sender"
			)
			cfg := rig.listeners[0].cfg
			for i := range 10 {
				keepEnded(t, rig.client(), "sweep-before-"+strconv.Itoa(i), 0)
			}
			sweep := newKeptRoleSweep()
			sweepAgain(t, cfg, sweep)

			recreateStream(t, rig.client(), tc.sameIdentity)
			held := keepOnNewStream(t, rig, role, sender, "a copy kept on the stream that went back")
			if tc.grown {
				for i := range 12 {
					keepEnded(t, rig.client(), "sweep-after-"+strconv.Itoa(i), 0)
				}
			}
			if last := streamLastSeq(t, rig.client()); held.sequence >= sweep.from || (last+1 >= sweep.from) != tc.grown {
				t.Fatalf("the copy on the stream that went back is at %d and the stream ends at %d, the walk left at %d; want the copy below it, and the stream's end past it only in a grown row (grown: %v)", held.sequence, last, sweep.from, tc.grown)
			}
			rig.moveClock(roleKeepWindow + time.Minute)
			sweepAgain(t, cfg, sweep)
			rig.waitDeadLetter(held)
			rig.waitPassed(role, held.sequence)
		})
	}
}

func restoreNotificationStream(t *testing.T, client *bus.Client, snap testnats.StreamSnapshot) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	for attempt := 1; ; attempt++ {
		_ = client.JS().DeleteStream(bus.Stream)
		err := testnats.RestoreStream(ctx, client.Conn, bus.Stream, snap)
		if err == nil {
			break
		}
		if attempt == 5 {
			t.Fatalf("restore the notification stream, attempt %d: %v", attempt, err)
		}
	}
	waitFor(t, "the restored notification stream read again", func() bool {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, err := client.StreamID(ctx)
		return err == nil
	})
}

func TestARestoreThatDropsACursorWriteAPassRestedOnEndsTheCopyAgain(t *testing.T) {
	t.Parallel()
	rig := newHourRig(t)
	const (
		role     = "sweep-snapshot-ended"
		sender   = "ses_sweep_snapshot_sender"
		heldRole = "sweep-snapshot-held"
	)
	cfg := rig.listeners[0].cfg
	ended := rig.keep(role, listenerCopy(role, sender, "a copy whose end the restore drops"))
	held := rig.keep(heldRole, listenerCopy(heldRole, "", "a copy whose lane holds the walk"))
	unreadableLaneHead(t, rig.client(), heldRole)
	snapCtx, cancelSnap := context.WithTimeout(context.Background(), time.Minute)
	snap, err := testnats.SnapshotStream(snapCtx, rig.client().Conn, bus.Stream)
	cancelSnap()
	if err != nil {
		t.Fatal(err)
	}

	rig.moveClock(roleKeepWindow + time.Minute)
	sweep := newKeptRoleSweep()
	sweepAgain(t, cfg, sweep)
	rig.waitDeadLetter(ended)
	rig.waitPassed(role, ended.sequence)
	sweepAgain(t, cfg, sweep)
	walkedIn := sweep.leader.Stream
	if sweep.from != held.sequence {
		t.Fatalf("the walk starts at %d after the pass that read role %s's cursor past its copy, want %d, the held copy", sweep.from, role, held.sequence)
	}
	sweepAgain(t, cfg, sweep)
	if sweep.mark.Sequence <= held.sequence {
		t.Errorf("after a pass that walked only the held copy, the message the next pass reads back is at %d, want role %s's cursor past its copy, above the held copy at %d: the start still rests on that cursor write", sweep.mark.Sequence, role, held.sequence)
	}

	restoreNotificationStream(t, rig.client(), snap)
	if letters := rig.deadLetters(sender, ended.item.EventID); len(letters) != 0 {
		t.Fatalf("the restored stream holds the dead letter %+v, want none: it was stored after the snapshot", letters)
	}
	if cursor := rig.cursor(role); cursor.Kept >= ended.sequence {
		t.Fatalf("role %s's cursor on the restored stream is %+v, want it short of the copy at %d: its end was written after the snapshot", role, cursor, ended.sequence)
	}
	for i := 0; i < 3 && len(rig.deadLetters(sender, ended.item.EventID)) == 0; i++ {
		sweepAgain(t, cfg, sweep)
	}
	if sweep.leader.Stream != walkedIn {
		t.Fatalf("the pass read the restored stream under identity %q, want %q", sweep.leader.Stream, walkedIn)
	}
	rig.waitDeadLetter(ended)
	rig.waitPassed(role, ended.sequence)
}

func TestALaneHeadReadThatSaysNothingIsLeftStillHoldsAWalkedCopyPastItsCursor(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	const role = "sweep-stale-head"
	keepEnded(t, harness.client, role, 0)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	stored, err := harness.client.LastStoredMessage(ctx, bus.KeptRoleSubject(role))
	if err != nil {
		t.Fatalf("read role %s's kept lane: %v", role, err)
	}
	finished := walkedKeptCopy{KeptPosition: bus.KeptPosition{Sequence: stored.Sequence, Stored: stored.Time}}
	lane := keptLane{role: role}

	var control keptSweepHold
	if left := laneHasCopiesLeft(ctx, harness.config, lane, []walkedKeptCopy{finished}, &control); left || control.kept.Sequence != 0 {
		t.Fatalf("control: the lane whose cursor passed its one walked copy reads left %v and holds %+v, want nothing left and no hold", left, control)
	}
	newer := walkedKeptCopy{KeptPosition: bus.KeptPosition{Sequence: stored.Sequence + 1000, Stored: time.Now()}}
	var hold keptSweepHold
	left := laneHasCopiesLeft(ctx, harness.config, lane, []walkedKeptCopy{finished, newer}, &hold)
	if !left {
		t.Fatalf("the lane head read says no copy is left, and the sweep still holds one past the cursor: want a drain woken, which gives that copy up or ends it")
	}
	if hold.kept != newer || hold.role != role || hold.reason != keptSweepHoldLeft {
		t.Fatalf("the walk is held at %+v, want role %s's walked copy at %d past its cursor at %d", hold, role, newer.Sequence, stored.Sequence)
	}
}

// TestACursorWrittenPastThePassesEndLeavesTheCopyItPassesHeld keeps a copy on a role's lane with no
// cursor and has a pass hold it. During the next pass, after its read of the kept end and before
// its read of the lane's head, another listener writes the lane's cursor past the copy, at a
// sequence past the pass's end. The pass validates what it read through its end alone, so it must
// still hold the copy, in its state and in the index a drain reads: a restore to a snapshot that
// keeps the message at the pass's end and drops that cursor write would otherwise leave the copy
// named by no index and passed by no cursor, and a drain would count it covered. The control writes
// the same cursor before the pass, at or below its end, and the pass lets the copy go.
func TestACursorWrittenPastThePassesEndLeavesTheCopyItPassesHeld(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		during bool
	}{
		{name: "control: the cursor written before the pass"},
		{name: "the cursor written during the pass, past its end", during: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			reads := bustest.StartUnreadableReads(t, testnats.URL(t))
			harness := newListenerDeliveryHarnessOn(t, setupPublishTestClientOn(t, reads.URL()))
			direct := setupPublishTestClient(t)
			cfg := harness.config
			const role = "sweep-cursor-past-end"
			lane := keptLane{role: role}
			kept := keepUnended(t, harness.client, role)
			keepEnded(t, harness.client, role+"-other", 0)
			sweep := newKeptRoleSweep()
			sweepAgain(t, cfg, sweep)
			holds := func() (bool, bool) {
				named := func(c keptIndexCopy) bool { return c.seq == kept }
				return slices.ContainsFunc(sweep.held.lanes[role][0], named), slices.Contains(cfg.keptIndex.view(lane).copies, kept)
			}
			if held, indexed := holds(); !held || !indexed {
				t.Fatalf("UNKNOWN: after the first pass the sweep holds role %s's copy at %d: %t, its index names it: %t; want both, so the second pass has a copy to let go", role, kept, held, indexed)
			}
			type cursorWrite struct {
				seq uint64
				err error
			}
			written := make(chan cursorWrite, 1)
			write := func() {
				body, err := json.Marshal(bus.KeptRoleCursor{Kept: kept})
				if err != nil {
					written <- cursorWrite{err: err}
					return
				}
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				seq, err := direct.PublishCursorAt(ctx, lane.cursorSubject(), body, 0)
				written <- cursorWrite{seq: seq, err: err}
			}
			if row.during {
				var fired atomic.Bool
				reads.Before(func(read bustest.StoredRead) {
					if read.Kind == bustest.LastRead && read.Subject == lane.subject() && fired.CompareAndSwap(false, true) {
						write()
					}
				})
			} else {
				write()
			}
			sweepAgain(t, cfg, sweep)
			var cursor cursorWrite
			select {
			case cursor = <-written:
			default:
				t.Fatalf("UNKNOWN: the second pass never read role %s's lane head, so no cursor was written during it", role)
			}
			if cursor.err != nil {
				t.Fatalf("write role %s's cursor past its copy at %d: %v", role, kept, cursor.err)
			}
			if past := cursor.seq > sweep.mark.Sequence; past != row.during {
				t.Fatalf("UNKNOWN: role %s's cursor was written at %d and the pass read through %d; want the write past the pass's end: %t", role, cursor.seq, sweep.mark.Sequence, row.during)
			}
			held, indexed := holds()
			t.Logf("role %s's copy at %d, its cursor written at %d, the pass through %d: held %t, indexed %t", role, kept, cursor.seq, sweep.mark.Sequence, held, indexed)
			if held != row.during || indexed != row.during {
				t.Fatalf("after the pass the sweep holds role %s's copy at %d: %t, its index names it: %t; want %t: the cursor that passed it was written at %d, the pass read through %d",
					role, kept, held, indexed, row.during, cursor.seq, sweep.mark.Sequence)
			}
		})
	}
}

func TestAStreamWithNoIdentityIsWalkedFromItsFirstCopy(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarnessOn(t, setupPublishTestClient(t, bus.WithKeepInterval(time.Hour)))
	cfg := harness.config
	cfg.now = func() time.Time { return time.Now().Add(2 * time.Hour) }
	const role = "sweep-no-identity"
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	item := listenerCopy(role, "", "a copy kept on a stream with no identity")
	ack, err := harness.client.PublishStoredAck(ctx, bus.KeptRoleSubject(role), item, bus.KeptMsgID(bus.MsgIDKey(item).String(), role))
	if err != nil {
		t.Fatalf("keep a copy on role %s's lane: %v", role, err)
	}
	js := harness.client.JS()
	info, err := js.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatalf("read the notification stream: %v", err)
	}
	unidentified := info.Config
	unidentified.Metadata = maps.Clone(info.Config.Metadata)
	delete(unidentified.Metadata, bus.StreamIDMetadataKey)
	if _, err := js.UpdateStream(&unidentified); err != nil {
		t.Fatalf("remove the stream's identity: %v", err)
	}
	walked := func() int64 {
		t.Helper()
		return counterValue(t, metricsBody(t, harness), sweepWalkedSeries)
	}

	sweep := newKeptRoleSweep()
	sweepAgain(t, cfg, sweep)
	waitFor(t, "role "+role+"'s cursor passing its copy, whose hour ended", func() bool {
		stored, err := harness.client.ReadKeptRoleCursor(ctx, role)
		return err == nil && stored.Cursor.Kept >= ack.Sequence
	})
	if got := walked(); got != 1 {
		t.Fatalf("%s is %d after the first pass over a stream with no identity, want its one copy", sweepWalkedSeries, got)
	}
	sweepAgain(t, cfg, sweep)
	if got := walked(); got != 2 {
		t.Fatalf("%s is %d after the second pass, want the copy read again: with no identity each pass walks from the first copy", sweepWalkedSeries, got)
	}
}

func TestTheNextWalkStartsAtTheOldestCopyAnyLaneHoldsItAt(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	keepHeld := func(role string) uint64 {
		t.Helper()
		item := listenerCopy(role, "", "a copy whose lane's cursor no read can decode")
		ack, err := harness.client.PublishStoredAck(ctx, bus.KeptRoleSubject(role), item, bus.KeptMsgID(bus.MsgIDKey(item).String(), role))
		if err != nil {
			t.Fatalf("keep a copy on role %s's lane: %v", role, err)
		}
		unreadableLaneHead(t, harness.client, role)
		return ack.Sequence
	}
	oldest := keepHeld("sweep-oldest-b")
	keepEnded(t, harness.client, "sweep-oldest-ended-1", 0)
	keepHeld("sweep-oldest-a")
	keepEnded(t, harness.client, "sweep-oldest-ended-2", 0)
	keepHeld("sweep-oldest-c")
	keepEnded(t, harness.client, "sweep-oldest-ended-3", 0)
	walked := func() int64 {
		t.Helper()
		return counterValue(t, metricsBody(t, harness), sweepWalkedSeries)
	}

	sweep := newKeptRoleSweep()
	sweepAgain(t, harness.config, sweep)
	if got := walked(); got != 6 {
		t.Fatalf("%s is %d after the first pass, want the six copies", sweepWalkedSeries, got)
	}
	if sweep.from != oldest {
		t.Fatalf("the next walk starts at %d, want %d, the oldest copy a lane holds it at", sweep.from, oldest)
	}
	sweepAgain(t, harness.config, sweep)
	if got := walked(); got != 12 {
		t.Fatalf("%s is %d after the second pass, want twelve: the six copies again, from the oldest held one on", sweepWalkedSeries, got)
	}
	if sweep.from != oldest {
		t.Fatalf("the walk after the second pass starts at %d, want %d, the oldest copy a lane still holds it at", sweep.from, oldest)
	}
}

func TestTheSweepReportsTheCopiesItWalkedAndTheCopyThatHoldsItsWalk(t *testing.T) {
	t.Parallel()
	rig := newHourRig(t)
	const role = "sweep-held-back"
	first := rig.listeners[0]
	held := rig.keep(role, listenerCopy(role, "", "a copy whose lane's cursor no read can decode"))
	unreadableLaneHead(t, rig.client(), role)
	sweep := newKeptRoleSweep()
	holdAge := func() int64 {
		t.Helper()
		return counterValue(t, metricsBody(t, first.harness), sweepHoldAgeSeries)
	}
	heldBack := func() []map[string]any {
		return linesIn(first.harness.logs.String(), sweepHeldBackLine, map[string]any{"role": role})
	}

	sweepAgain(t, first.cfg, sweep)
	if walked := rig.count(sweepWalkedSeries); walked != 1 {
		t.Fatalf("%s is %d after the first pass, want the one copy", sweepWalkedSeries, walked)
	}
	if age := holdAge(); age >= 60 {
		t.Fatalf("%s is %d after the first pass, want the age of the copy just kept, under a minute", sweepHoldAgeSeries, age)
	}
	if lines := heldBack(); len(lines) != 0 {
		t.Fatalf("the first pass logged %v, want no line: the copy is not two hours old", lines)
	}

	rig.moveClock(2*time.Hour + time.Minute)
	sweepAgain(t, first.cfg, sweep)
	if walked := rig.count(sweepWalkedSeries); walked != 2 {
		t.Fatalf("%s is %d after the second pass, want the copy read once in each pass", sweepWalkedSeries, walked)
	}
	if age := holdAge(); age < int64((2*time.Hour)/time.Second) {
		t.Fatalf("%s is %d after the clock moved two hours on, want the copy's age, at least %d", sweepHoldAgeSeries, age, int64((2*time.Hour)/time.Second))
	}
	lines := heldBack()
	if len(lines) != 1 || lines[0]["level"] != "WARN" || lines[0]["sequence"] != float64(held.sequence) {
		t.Fatalf("the second pass logged %v, want one WARN naming role %s and the copy at %d", lines, role, held.sequence)
	}

	readableLaneHead(t, rig.client(), role)
	sweepAgain(t, first.cfg, sweep)
	rig.waitPassed(role, held.sequence)
	sweepAgain(t, first.cfg, sweep)
	if age := holdAge(); age != 0 {
		t.Fatalf("%s is %d once the lane's handover ended its copy, want 0: no copy holds the walk", sweepHoldAgeSeries, age)
	}
	if lines := heldBack(); len(lines) != 2 {
		t.Fatalf("the passes logged %d lines naming role %s, want two: the second pass's, and the third's, whose head read found the copy still past the cursor", len(lines), role)
	}
}

func ageOutAfterTheWalk(t *testing.T, harness listenerDeliveryHarness, below uint64) (listenerDeliveryHandlerConfig, *atomic.Bool) {
	t.Helper()
	cfg := harness.config
	cfg.now = func() time.Time { return time.Now().Add(72*time.Hour + time.Minute) }
	aged := &atomic.Bool{}
	cfg.consumerGrant = answeredBy(func(context.Context) (bool, error) {
		if aged.CompareAndSwap(false, true) {
			t.Logf("the pass reads the takeover records after its walk and before its lane-head reads: the messages below %d leave the stream, as age removes them", below)
			if err := harness.client.JS().PurgeStream(bus.Stream, &natsgo.StreamPurgeRequest{Sequence: below}); err != nil {
				t.Errorf("remove the messages below %d from the stream, as age removes them: %v", below, err)
			}
		}
		return false, nil
	})
	return cfg, aged
}

func keptCopiesAt(t *testing.T, client *bus.Client, now time.Time) []bus.StoredMessage {
	t.Helper()
	var copies []bus.StoredMessage
	for _, family := range [...]string{bus.KeptRoleSubject(">"), bus.KeptRoleForSubjects(">")} {
		stored, err := readStored(testwait.Context(t), client, family)
		if err != nil {
			t.Fatalf("read the kept copies on %s: %v", family, err)
		}
		copies = append(copies, stored...)
	}
	slices.SortFunc(copies, func(a, b bus.StoredMessage) int { return cmp.Compare(a.Sequence, b.Sequence) })
	for _, stored := range copies {
		lane, _ := keptLaneOf(stored.Subject)
		t.Logf("role %s's copy at %d on %s is %s old by the pass's clock", lane.role, stored.Sequence, stored.Subject, now.Sub(stored.Time).Round(time.Second))
	}
	return copies
}

func TestACopyThatLeftTheStreamByAgeBeforeItsLaneHeadReadHoldsNoWalk(t *testing.T) {
	t.Parallel()
	t.Run("the lane's cursor still stored", func(t *testing.T) {
		t.Parallel()
		harness := newListenerDeliveryHarness(t)
		const role = "sweep-aged-out"
		gone := keepUnended(t, harness.client, role)
		cursor := writeCursor(t, harness.client, role, bus.KeptRoleCursor{Kept: gone}, 0)
		for i := range 3 {
			keepEnded(t, harness.client, role+"-later-"+strconv.Itoa(i), 0)
		}
		cfg, aged := ageOutAfterTheWalk(t, harness, gone+1)
		copies := keptCopiesAt(t, harness.client, cfg.now())
		last := copies[len(copies)-1].Sequence
		t.Logf("role %s's cursor at %d passes its copy at %d, which leaves the stream after the walk; the cursor stays", role, cursor, gone)
		walked := func() int64 {
			t.Helper()
			return counterValue(t, metricsBody(t, harness), sweepWalkedSeries)
		}

		sweep := newKeptRoleSweep()
		sweepAgain(t, cfg, sweep)
		if !aged.Load() {
			t.Fatalf("the pass never read the takeover records between its walk and its lane-head reads, so role %s's copy at %d never left the stream", role, gone)
		}
		firstWalked := walked()
		holdAge := counterValue(t, metricsBody(t, harness), sweepHoldAgeSeries)
		t.Logf("the first pass walked %d copies; the next walk starts at %d, and %s reads %d", firstWalked, sweep.from, sweepHoldAgeSeries, holdAge)
		switch {
		case sweep.from == gone:
			t.Errorf("the next walk starts at %d, role %s's copy that left the stream by age before its lane head read; want past %d, the last copy the walk read", sweep.from, role, last)
		case sweep.from <= last:
			t.Errorf("the next walk starts at %d, want past %d, the last copy the walk read", sweep.from, last)
		}
		if holdAge != 0 {
			t.Errorf("%s is %d after the pass, want 0: no copy the stream holds holds the walk, and role %s's copy at %d, 72 hours and a minute old, left it", sweepHoldAgeSeries, holdAge, role, gone)
		}
		if lines := linesIn(harness.logs.String(), sweepHeldBackLine, map[string]any{"role": role}); len(lines) != 0 {
			t.Errorf("the pass logged %v, want no line naming role %s: the copy at %d left the stream before its lane head read", lines, role, gone)
		}

		from := sweep.from
		sweepAgain(t, cfg, sweep)
		if again := walked() - firstWalked; again != 0 {
			t.Errorf("the next pass walked %d copies again from %d, want none: nothing was stored after the first pass's bound at %d, and a walk held at the copy that left starts again at the stream's oldest kept copies", again, from, last)
		}
	})
	const keptFor = 2 * time.Hour
	for _, row := range []struct {
		name, role        string
		goneFor, newerFor time.Duration
		ahead             time.Duration
		warned            bool
	}{
		{name: "the lane's cursor left with it, a newer copy on the lane", role: "sweep-aged-out-cursor", ahead: 72*time.Hour + time.Minute, warned: true},
		{name: "a keep-time lane's cursor left with it, a newer copy on that lane", role: "sweep-aged-out-cursor-for", goneFor: keptFor, newerFor: keptFor, ahead: 2*time.Hour + 30*time.Minute},
		{name: "the default lane's cursor left with it, a newer copy on a keep-time lane", role: "sweep-aged-out-cursor-to-for", newerFor: keptFor, ahead: 2*time.Hour + 30*time.Minute},
		{name: "a keep-time lane's cursor left with it, a newer copy on the default lane", role: "sweep-aged-out-cursor-from-for", goneFor: keptFor, ahead: 2*time.Hour + 30*time.Minute, warned: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			harness := newListenerDeliveryHarness(t)
			role := row.role
			goneLane, newerLane := keptLane{role: role, keepFor: row.goneFor}, keptLane{role: role, keepFor: row.newerFor}
			gone := keepUnendedOn(t, harness.client, goneLane)
			cursor := writeCursorOn(t, harness.client, goneLane, bus.KeptRoleCursor{Kept: gone}, 0)
			newer := keepUnendedOn(t, harness.client, newerLane)
			keepEnded(t, harness.client, role+"-later", 0)
			cfg, aged := ageOutAfterTheWalk(t, harness, cursor+1)
			cfg.now = func() time.Time { return time.Now().Add(row.ahead) }
			keptCopiesAt(t, harness.client, cfg.now())
			t.Logf("role %s's cursor at %d on %s passes its copy at %d on %s, and both leave the stream after the walk; no cursor passes its copy at %d on %s, which stays", role, cursor, goneLane.cursorSubject(), gone, goneLane.subject(), newer, newerLane.subject())

			sweep := newKeptRoleSweep()
			sweepAgain(t, cfg, sweep)
			if !aged.Load() {
				t.Fatalf("the pass never read the takeover records between its walk and its lane-head reads, so role %s's copy at %d and its cursor never left the stream", role, gone)
			}
			holdAge := counterValue(t, metricsBody(t, harness), sweepHoldAgeSeries)
			t.Logf("the next walk starts at %d, and %s reads %d", sweep.from, sweepHoldAgeSeries, holdAge)
			switch {
			case sweep.from == gone:
				t.Errorf("the next walk starts at %d, role %s's copy on %s that left the stream with its cursor before its lane head read; want %d, its copy on %s no cursor passes, which the stream holds", sweep.from, role, goneLane.subject(), newer, newerLane.subject())
			case sweep.from != newer:
				t.Errorf("the next walk starts at %d, want %d, role %s's copy on %s no cursor passes, which the stream holds", sweep.from, newer, role, newerLane.subject())
			}
			if low, high := int64(row.ahead/time.Second), int64((row.ahead+time.Minute)/time.Second); holdAge < low || holdAge >= high {
				t.Errorf("%s is %d after the pass, want the age of role %s's copy at %d on %s by the pass's clock, at least %d and under %d", sweepHoldAgeSeries, holdAge, role, newer, newerLane.subject(), low, high)
			}
			lines := linesIn(harness.logs.String(), sweepHeldBackLine, map[string]any{"role": role})
			for _, line := range lines {
				if line["sequence"] != float64(newer) {
					t.Errorf("the pass logged %v, want every line naming role %s to name its copy at %d, which the stream holds, and none its copy at %d, which left it", line, role, newer, gone)
				}
			}
			switch {
			case row.warned && (len(lines) != 1 || lines[0]["level"] != "WARN"):
				t.Errorf("the pass logged %v naming role %s, want one WARN naming its copy at %d on %s, %s old, past the warning age of its keep window", lines, role, newer, newerLane.subject(), row.ahead)
			case !row.warned && len(lines) != 0:
				t.Errorf("the pass logged %v naming role %s, want no line: its copy at %d on %s is %s old, short of the warning age of its keep window", lines, role, newer, newerLane.subject(), row.ahead)
			}
		})
	}
}

func TestACopyThatLeftTheStreamPastAStoredCursorHoldsNoWalkAndTheLaterCopyDoes(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	const role = "sweep-cursor-short"
	finished := keepUnended(t, harness.client, role)
	gone := keepUnended(t, harness.client, role)
	cursor := writeCursor(t, harness.client, role, bus.KeptRoleCursor{Kept: finished}, 0)
	later := keepUnended(t, harness.client, role)
	keepEnded(t, harness.client, role+"-ended", 0)
	cfg, aged := ageOutAfterTheWalk(t, harness, gone+1)
	keptCopiesAt(t, harness.client, cfg.now())
	t.Logf("role %s's cursor at %d names its copy at %d finished and stands short of its copy at %d; both copies leave the stream after the walk, and the cursor and the copy at %d, which no cursor passes, stay", role, cursor, finished, gone, later)

	sweep := newKeptRoleSweep()
	sweepAgain(t, cfg, sweep)
	if !aged.Load() {
		t.Fatalf("the pass never read the takeover records between its walk and its lane-head reads, so role %s's copies at %d and %d never left the stream", role, finished, gone)
	}
	t.Logf("the next walk starts at %d", sweep.from)
	switch {
	case sweep.from == gone:
		t.Errorf("the next walk starts at %d, role %s's copy past its stored cursor that left the stream before its lane head read; want %d, its copy past the cursor that the stream holds", sweep.from, role, later)
	case sweep.from != later:
		t.Errorf("the next walk starts at %d, want %d, role %s's copy past its stored cursor that the stream holds", sweep.from, later, role)
	}
	lines := linesIn(harness.logs.String(), sweepHeldBackLine, map[string]any{"role": role})
	if len(lines) != 1 || lines[0]["level"] != "WARN" || lines[0]["sequence"] != float64(later) {
		t.Errorf("the pass logged %v naming role %s, want one WARN naming its copy at %d, which the stream holds, 72 hours and a minute old, and none its copy at %d, which left it", lines, role, later, gone)
	}
}

func TestACopyThatLeftTheStreamAfterAnEarlierLaneHeadReadHoldsNoWalk(t *testing.T) {
	t.Parallel()
	const (
		readFirst = "sweep-two-lane-a"
		readLast  = "sweep-two-lane-b"
	)
	proxy := testnats.StartProxy(t, testnats.URL(t))
	harness := newListenerDeliveryHarnessOn(t, setupPublishTestClientOn(t, proxy.URL()))
	direct := setupPublishTestClient(t)
	gone := keepUnended(t, harness.client, readLast)
	held := keepUnended(t, harness.client, readFirst)
	keepEnded(t, harness.client, "sweep-two-lane-ended", 0)
	cfg := harness.config
	cfg.now = func() time.Time { return time.Now().Add(72*time.Hour + time.Minute) }
	keptCopiesAt(t, harness.client, cfg.now())
	subject, err := json.Marshal(bus.KeptRoleSubject(readLast))
	if err != nil {
		t.Fatal(err)
	}
	read := proxy.Withhold("$JS.API.STREAM.MSG.GET."+bus.Stream, `"last_by_subj":`+string(subject))
	t.Cleanup(read.Release)
	t.Logf("role %s's copy at %d and role %s's copy at %d wait past a cursor of 0; the pass reads role %s's lane head first, and its read of role %s's waits at the proxy", readLast, gone, readFirst, held, readFirst, readLast)

	sweep := newKeptRoleSweep()
	ctx := testwait.Context(t)
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		sweepPassEnded(ctx, cfg, sweep)
	}()
	testwait.Receive(t, "the pass's read of role "+readLast+"'s lane head, after its read of role "+readFirst+"'s", read.Held())
	t.Logf("the pass has read role %s's lane head and waits for its read of role %s's: the messages below %d leave the stream, as age removes them", readFirst, readLast, gone+1)
	if err := direct.JS().PurgeStream(bus.Stream, &natsgo.StreamPurgeRequest{Sequence: gone + 1}); err != nil {
		t.Fatalf("remove the messages below %d from the stream, as age removes them: %v", gone+1, err)
	}
	read.Release()
	testwait.Receive(t, "the pass to return", returned)
	t.Logf("the next walk starts at %d", sweep.from)
	switch {
	case sweep.from == gone:
		t.Errorf("the next walk starts at %d, role %s's copy that left the stream after role %s's lane head read and before its own; want %d, role %s's copy, which the stream holds", sweep.from, readLast, readFirst, held, readFirst)
	case sweep.from != held:
		t.Errorf("the next walk starts at %d, want %d, role %s's copy, which the stream holds", sweep.from, held, readFirst)
	}
	lines := linesIn(harness.logs.String(), sweepHeldBackLine, nil)
	if len(lines) != 1 || lines[0]["level"] != "WARN" || lines[0]["role"] != readFirst || lines[0]["sequence"] != float64(held) {
		t.Errorf("the pass logged %v, want one WARN naming role %s's copy at %d, which the stream holds, 72 hours and a minute old, and none role %s's copy at %d, which left it", lines, readFirst, held, readLast, gone)
	}
}

func TestALaneNeverDrainedStillHoldsTheWalkAtTheCopyTheStreamHolds(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	const role = "sweep-never-drained"
	waiting := keepUnended(t, harness.client, role)
	keepEnded(t, harness.client, role+"-ended", 0)
	keptCopiesAt(t, harness.client, harness.config.now())
	t.Logf("role %s's lane holds its copy at %d and no cursor message, so the pass's head read of it finds no cursor", role, waiting)

	sweep := newKeptRoleSweep()
	sweepAgain(t, harness.config, sweep)
	info, err := harness.client.JS().StreamInfo(bus.Stream)
	if err != nil {
		t.Fatalf("read the notification stream: %v", err)
	}
	holdAge := counterValue(t, metricsBody(t, harness), sweepHoldAgeSeries)
	t.Logf("the next walk starts at %d, %s reads %d, and the stream's first sequence is %d", sweep.from, sweepHoldAgeSeries, holdAge, info.State.FirstSeq)
	if info.State.FirstSeq > waiting {
		t.Fatalf("the stream's first sequence is %d, past role %s's copy at %d; want the stream to hold the copy", info.State.FirstSeq, role, waiting)
	}
	if sweep.from != waiting {
		t.Errorf("the next walk starts at %d, want %d, role %s's copy, which the stream holds and no handover ended", sweep.from, waiting, role)
	}
	if holdAge >= 60 {
		t.Errorf("%s is %d after the pass, want the age of role %s's copy kept just now, under a minute", sweepHoldAgeSeries, holdAge, role)
	}
}

func TestTheSweepWarnsOfTheCopyHoldingItsWalkOnceThatCopyIsTwoHoursOld(t *testing.T) {
	t.Parallel()
	const (
		role    = "sweep-held-two-hours"
		younger = time.Hour + 59*time.Minute
		warned  = 2 * time.Hour
	)
	rig := newHourRig(t)
	first := rig.listeners[0]
	held := rig.keep(role, listenerCopy(role, "", "a copy whose lane's cursor no read can decode"))
	unreadableLaneHead(t, rig.client(), role)
	sweep := newKeptRoleSweep()
	holdAge := func() int64 {
		t.Helper()
		return counterValue(t, metricsBody(t, first.harness), sweepHoldAgeSeries)
	}
	heldBack := func() []map[string]any {
		return linesIn(first.harness.logs.String(), sweepHeldBackLine, map[string]any{"role": role})
	}

	rig.holdClock(held.stored.Add(younger))
	t.Logf("the first pass reads role %s's copy at %d as %s old", role, held.sequence, younger)
	sweepAgain(t, first.cfg, sweep)
	if lines := heldBack(); len(lines) != 0 {
		t.Fatalf("the pass over a copy %s old logged %v, want no line: the copy is not two hours old", younger, lines)
	}
	if age := holdAge(); age != int64(younger/time.Second) {
		t.Fatalf("%s is %d after the first pass, want %d, the held copy's age", sweepHoldAgeSeries, age, int64(younger/time.Second))
	}

	rig.holdClock(held.stored.Add(warned))
	t.Logf("the next pass reads role %s's copy at %d as %s old", role, held.sequence, warned)
	sweepAgain(t, first.cfg, sweep)
	lines := heldBack()
	if len(lines) != 1 || lines[0]["level"] != "WARN" || lines[0]["sequence"] != float64(held.sequence) {
		t.Fatalf("the pass over a copy %s old logged %v, want one WARN naming role %s and the copy at %d", warned, lines, role, held.sequence)
	}
	if age := holdAge(); age != int64(warned/time.Second) {
		t.Fatalf("%s is %d after the next pass, want %d, the held copy's age", sweepHoldAgeSeries, age, int64(warned/time.Second))
	}
}

// TestASweepWhoseWalkFromItsHeldCopyStopsPartWayEndsEachCopyOfAHeldLane makes every read of the
// kept prefix from past the last pass's end (or past the first new copy) unreadable, so the next
// pass's walk stops part way, and checks that the held lane's copies still end. That pass still
// holds the copy the first pass named, so its walk starts there and reads that copy again before
// it stops. A drain reads the kept prefix too, so the reads heal once the walk has failed; the
// pass waits for its drains.
func TestASweepWhoseWalkFromItsHeldCopyStopsPartWayEndsEachCopyOfAHeldLane(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		read int
	}{
		{name: "the walk stops before the first copy kept since the last pass"},
		{name: "the walk stops after the first copy kept since the last pass", read: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			reads := bustest.StartUnreadableReads(t, testnats.URL(t))
			rig := newHourRigOn(t, reads.URL())
			const role, sender = "sweep-cut-walk", "ses_sweep_cut_walk_sender"
			listener := rig.listeners[0]
			held := rig.keep(role, listenerCopy(role, sender, "a copy the last pass holds"))
			sweepAgain(t, listener.cfg, listener.sweep)
			if index := listener.cfg.keptIndex.view(keptLane{role: role}); !index.ready || !slices.Contains(index.copies, held.sequence) {
				t.Fatalf("the index after the first pass is %+v, want it to name the held copy at %d", index, held.sequence)
			}
			from := listener.sweep.mark.Sequence + 1
			first := rig.keep(role, listenerCopy(role, sender, "the first copy kept since the last pass"))
			second := rig.keep(role, listenerCopy(role, sender, "the second copy kept since the last pass"))
			if row.read == 1 {
				from = first.sequence + 1
			}
			rig.moveClock(roleKeepWindow + time.Minute)
			reads.FailNextFrom(bus.KeptTopicPrefix+">", from, -1)
			ended := startSweepPass(rig.ctx, listener.cfg, listener.sweep)
			testwait.Eventually(t, "the pass's walk to fail on the unreadable kept prefix", func() bool {
				return len(linesIn(listener.harness.logs.String(), sweepWalkFailedLine, nil)) != 0
			})
			reads.Heal()
			testwait.Receive(t, "the pass, once the reads heal", ended)
			if stopped := linesIn(listener.harness.logs.String(), sweepWalkFailedLine, nil); len(stopped) != 1 || stopped[0]["read"] != float64(row.read+1) {
				t.Fatalf("the pass logged %v, want one walk that failed after it read %d copies: the held copy again and %d kept since the last pass", stopped, row.read+1, row.read)
			}
			rig.waitDeadLetter(held)
			rig.waitDeadLetter(first)
			rig.waitDeadLetter(second)
			rig.waitPassed(role, second.sequence)
		})
	}
}

func sweepPasses(t *testing.T, harness listenerDeliveryHarness) int64 {
	t.Helper()
	return max(0, counterValue(t, metricsBody(t, harness), sweepPassesSeries))
}

const sweepWalkFailedLine = "listener kept role sweep could not read the kept copies"

func walkLostWithItsConnection(t *testing.T, role string) (listenerDeliveryHarness, *keptRoleSweep) {
	t.Helper()
	proxy := testnats.StartProxy(t, testnats.URL(t))
	harness := newListenerDeliveryHarnessOn(t, setupPublishTestClientOn(t, proxy.URL()))
	kept := keepUnended(t, harness.client, role)
	writeCursor(t, harness.client, role, bus.KeptRoleCursor{Kept: kept}, 0)
	subject, err := json.Marshal(bus.KeptTopicPrefix + ">")
	if err != nil {
		t.Fatal(err)
	}
	read := proxy.Withhold("$JS.API.STREAM.MSG.GET."+bus.Stream, `"next_by_subj":`+string(subject))
	t.Cleanup(read.Release)
	t.Logf("role %s's copy at %d is under a minute old by the pass's clock, and its cursor passed it; the first pass walks from the stream's first kept copy, and its read of that copy waits at the proxy", role, kept)
	sweep := newKeptRoleSweep()
	ctx := testwait.Context(t)
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		sweepPassEnded(ctx, harness.config, sweep)
	}()
	testwait.Receive(t, "the pass's walk to send its read of the first kept copy", read.Held())
	if err := harness.client.Connection().ForceReconnect(); err != nil {
		t.Fatalf("reconnect the listener's connection in place while the walk's read waits: %v", err)
	}
	testwait.Receive(t, "the pass whose walk lost its read with its connection to return", returned)
	read.Release()
	lines := linesIn(harness.logs.String(), sweepWalkFailedLine, nil)
	if len(lines) != 1 || lines[0]["level"] != "WARN" {
		t.Fatalf("the pass logged %v, want one WARN that its walk could not read the kept copies", lines)
	}
	t.Logf("the pass's walk failed with its context live: %v", lines[0]["error"])
	return harness, sweep
}

func TestTheSweepCountsEachPassItCompletes(t *testing.T) {
	t.Parallel()
	t.Run("a completed pass counts one, and the next completed pass one more", func(t *testing.T) {
		t.Parallel()
		harness := newListenerDeliveryHarness(t)
		const role = "sweep-pass-completed"
		kept := keepUnended(t, harness.client, role)
		writeCursor(t, harness.client, role, bus.KeptRoleCursor{Kept: kept}, 0)
		sweep := newKeptRoleSweep()

		t.Logf("role %s's copy at %d is under a minute old by the pass's clock, and its cursor passed it; the first pass walks from the stream's first kept copy", role, kept)
		sweepAgain(t, harness.config, sweep)
		if passes := sweepPasses(t, harness); passes != 1 {
			t.Fatalf("%s is %d after the first pass, which walked the copy at %d to the walk's end, want 1", sweepPassesSeries, passes, kept)
		}

		t.Logf("the next pass walks from %d, past the copy at %d, and reads no copy", sweep.from, kept)
		sweepAgain(t, harness.config, sweep)
		if passes := sweepPasses(t, harness); passes != 2 {
			t.Fatalf("%s is %d after the second pass, which completed a walk that read no copy, want 2", sweepPassesSeries, passes)
		}
	})
	t.Run("a pass whose walk failed counts none", func(t *testing.T) {
		t.Parallel()
		harness, _ := walkLostWithItsConnection(t, "sweep-pass-walk-failed")
		if passes := sweepPasses(t, harness); passes != 0 {
			t.Errorf("%s is %d after a pass whose walk failed with its context live, want 0", sweepPassesSeries, passes)
		}
	})
	t.Run("a pass whose context ended between its walk and its lane-head reads counts none", func(t *testing.T) {
		t.Parallel()
		harness := newListenerDeliveryHarness(t)
		const role = "sweep-pass-cancelled"
		kept := keepUnended(t, harness.client, role)
		writeCursor(t, harness.client, role, bus.KeptRoleCursor{Kept: kept}, 0)
		ctx, cancel := context.WithCancel(testwait.Context(t))
		defer cancel()
		cfg := harness.config
		barrier := &atomic.Bool{}
		cfg.consumerGrant = answeredBy(func(context.Context) (bool, error) {
			if barrier.CompareAndSwap(false, true) {
				t.Logf("the pass reads the takeover records after its walk and before its lane-head reads: its context ends here")
			}
			cancel()
			return false, nil
		})

		t.Logf("role %s's copy at %d is under a minute old by the pass's clock, and its cursor passed it; the pass walks from the stream's first kept copy", role, kept)
		sweepPassEnded(ctx, cfg, newKeptRoleSweep())
		if !barrier.Load() {
			t.Fatalf("the pass never read the takeover records between its walk and its lane-head reads, so its context never ended there")
		}
		if walked := counterValue(t, metricsBody(t, harness), sweepWalkedSeries); walked != 1 {
			t.Fatalf("%s is %d after the pass, want 1: its walk read the copy at %d before its context ended", sweepWalkedSeries, walked, kept)
		}
		if passes := sweepPasses(t, harness); passes != 0 {
			t.Errorf("%s is %d after a pass whose context ended between its walk and its lane-head reads, want 0", sweepPassesSeries, passes)
		}
	})
	t.Run("a completed pass after a failed walk counts one, with no restart", func(t *testing.T) {
		t.Parallel()
		harness, sweep := walkLostWithItsConnection(t, "sweep-pass-after-failed-walk")
		t.Logf("the next pass of the same loop, with nothing held at the proxy, walks from %d", sweep.from)
		sweepAgain(t, harness.config, sweep)
		if passes := sweepPasses(t, harness); passes != 1 {
			t.Errorf("%s is %d after a failed walk and the completed pass after it, want 1", sweepPassesSeries, passes)
		}
	})
}
