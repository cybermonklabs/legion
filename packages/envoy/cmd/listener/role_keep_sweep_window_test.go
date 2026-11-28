package main

// The kept-role sweep's walk of the kept copies: what a pass reads off the wire once an earlier
// pass of its loop has finished the copies before it, and the copies whose lanes a pass cannot say
// are finished, which every later pass of that loop walks again until a handover ends them.

import (
	"context"
	"encoding/json"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
)

// The sweep's own readings, by the harness's series names for the listener's
// envoy_role_kept_sweep_walked_total and envoy_role_kept_sweep_hold_age_seconds, and the line a
// pass writes when its walk is held at a copy two hours old or older.
const (
	sweepWalkedSeries  = "test_role_kept_sweep_walked"
	sweepHoldAgeSeries = "test_role_kept_sweep_hold_age"
	sweepHeldBackLine  = "listener kept role sweep's walk is held back at a copy two hours old or older"
)

// keepEnded stores a copy of a message to role on role's kept lane, as a keep stores one, and
// writes role's drain cursor past it, as a walk writes it once it has ended the copy, with no
// stored-message read. expected is the sequence of role's cursor before the write, 0 for a lane
// that has none; the cursor's new sequence is returned.
func keepEnded(t *testing.T, client *bus.Client, role string, expected uint64) uint64 {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	item := listenerCopy(role, "", "a copy a walk has ended")
	ack, err := client.PublishStoredAck(ctx, bus.KeptRoleSubject(role), item, bus.KeptMsgID(item.DedupeKey, role))
	if err != nil {
		t.Fatalf("keep a copy on role %s's lane: %v", role, err)
	}
	return writeCursor(t, client, role, bus.KeptRoleCursor{Kept: ack.Sequence}, expected)
}

// writeCursor writes cursor as role's drain cursor, as a walk writes it, over the cursor stored at
// expected (0 for none), and returns the new cursor's sequence.
func writeCursor(t *testing.T, client *bus.Client, role string, cursor bus.KeptRoleCursor, expected uint64) uint64 {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	body, err := json.Marshal(cursor)
	if err != nil {
		t.Fatal(err)
	}
	seq, err := client.PublishCursorAt(ctx, bus.KeptRoleCursorSubject(role), body, expected)
	if err != nil {
		t.Fatalf("write role %s's drain cursor %+v over the one at %d: %v", role, cursor, expected, err)
	}
	return seq
}

// readableLaneHead writes role's drain cursor whole again, at its start, over the cursor no read
// can decode that unreadableLaneHead stored, so the lane's head reads again and every copy on it is
// past its cursor.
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

// The sweep's walk: a pass reads the kept copies from where the last completed pass of its loop
// left off, one stream read for each and one more that finds nothing past the last, and reads the
// head and the cursor of each lane it found there and of no other. The first pass finds 500 lanes,
// each holding one copy its cursor has passed, and reads every lane's head and cursor, the control
// that the wire reading sees those reads; the next pass, after 5 of those lanes took one more copy
// each and their cursors passed it too, sends 6 reads of the next kept copy of any role, which the
// walk alone sends, and reads the head or the cursor of none of the 495 other lanes. A sweep that
// lists every lane the stream holds a copy on and reads each one's head and cursor, as it did
// before, sends no such read and reads all 500 lanes' heads and cursors again in that pass. The reads
// are counted off the wire by what each asks for (takeoverWire). A handover's passes read a lane's
// head and cursor as the sweep does, so the row starts none: the keeps are stored directly and every
// lane's cursor has passed its copies, and each pass returns once every handover it started has
// ended (sweepAgain).
func TestASweepPassWalksOnlyTheKeptCopiesNoPassOfItsLoopFinished(t *testing.T) {
	t.Parallel()
	const lanes, fresh = 500, 5
	harness := newListenerDeliveryHarness(t)
	cfg := harness.config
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
	// headsOf is how many reads of the heads and cursors of the lanes of named the pass sent.
	headsOf := func(reads takeoverReads, named []string) int {
		total := 0
		for _, role := range named {
			total += reads.heads[role]
		}
		return total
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
	second := pass()
	freshHeads, otherHeads := headsOf(second, roles[:fresh]), headsOf(second, roles[fresh:])
	t.Logf("the pass after %d lanes took one more ended copy each sent %d walk reads, %d head and cursor reads of those lanes and %d of the other %d", fresh, second.walks, freshHeads, otherHeads, lanes-fresh)
	if second.walks != fresh+1 || otherHeads != 0 {
		t.Fatalf("the pass after %d lanes took one more copy each sent %d reads of the next kept copy and read the heads and cursors of the %d other lanes %d times, want the %d copies and one read past them (%d), and none of the other lanes",
			fresh, second.walks, lanes-fresh, otherHeads, fresh, fresh+1)
	}
	if freshHeads < 2*fresh {
		t.Fatalf("the pass after %d lanes took one more copy each read those lanes' heads and cursors %d times, want each lane's head and cursor at least once (%d)", fresh, freshHeads, 2*fresh)
	}
}

// A lane whose head read fails in one pass holds the walk of the next at its copy: the next pass
// reads that lane again, after the copy's hour has ended, and the handover it starts ends the copy
// with a dead letter to its sender. The lane's cursor is one no read can decode
// (unreadableLaneHead), so the first pass's head read of the lane fails; the cursor is then written
// whole, at the lane's start, and the clock moved past the copy's hour.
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

// A lane passed over because a handover of its role was already running holds the walk of the
// next pass at its copy, which that pass reads and hands over once the handover is gone: after the
// copy's hour, that handover ends the copy with a dead letter to its sender. The row holds the
// role's guard through the first pass, as a running handover holds it (roleKeepGuards.tryHold).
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

// A new listener's first sweep pass walks every kept copy the stream holds, so a copy whose hour
// ended hours before the listener started is ended by that pass: the loop main.go starts
// (startKeptRoleSweep) has no place to start its walk from until a pass of its own has walked.
func TestANewListenersFirstSweepPassEndsACopyWhoseHourEndedHoursBefore(t *testing.T) {
	t.Parallel()
	rig := newHourRig(t)
	const (
		role   = "sweep-first-pass"
		sender = "ses_sweep_first_pass_sender"
	)
	held := rig.keep(role, listenerCopy(role, sender, "a copy kept hours before this listener started"))
	// Copies on other lanes after it, each ended, so the copy is neither the stream's newest nor
	// the only one.
	for i := range 3 {
		keepEnded(t, rig.client(), "sweep-first-pass-later-"+strconv.Itoa(i), 0)
	}
	rig.moveClock(3 * time.Hour)
	ctx, cancel := context.WithCancel(context.Background())
	done := startKeptRoleSweep(ctx, rig.listeners[0].cfg, hourSweepInterval, 0)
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

// A taken role - one a takeover record that is not finished names, which the sweep hands over
// whatever its lane holds (handOverTakenRole) - whose copy waits for a live holder holds the walk
// at that copy: once the record finishes the role is a lane like any other, and once the copy's
// hour ends the sweep's next pass reads the lane and its handover ends the copy with a dead letter
// to its sender. The record names a previous holder whose own subject holds one message to itself,
// with Next past it, as a pass that read to the subject's end leaves a record.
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

// recreateStream deletes the notification stream and has a listener's start create it again
// (setupPublishTestClient, bus.ConnectOwningStream), as a start after a hub moved without its
// stream's snapshot creates it: under a fresh identity (bus.StreamIDMetadataKey), numbering its
// messages from 1 again. A keeper of a running client that creates it first does the same. It
// waits until client reads an identity other than the one before.
func recreateStream(t *testing.T, client *bus.Client) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	before, err := client.StreamID(ctx)
	if err != nil {
		t.Fatalf("read the notification stream's identity: %v", err)
	}
	if err := client.JS().DeleteStream(bus.Stream); err != nil {
		t.Fatalf("delete the notification stream: %v", err)
	}
	setupPublishTestClient(t)
	waitFor(t, "the notification stream read under an identity other than "+before, func() bool {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		after, err := client.StreamID(ctx)
		return err == nil && after != before
	})
}

// The stream deleted and created again under a running sweep numbers its messages from 1, below
// where the sweep's last pass left its walk: the next pass reads the new stream's identity and walks
// it from its first copy, so a copy kept on the new stream is ended at the end of its hour, with a
// dead letter to its sender. Before the stream goes, a pass walks five copies their cursors have
// passed, so its walk is left past every sequence the new stream holds.
func TestACopyOnAStreamCreatedAgainUnderARunningSweepIsEnded(t *testing.T) {
	t.Parallel()
	rig := newHourRig(t)
	const (
		role   = "sweep-new-stream"
		sender = "ses_sweep_new_stream_sender"
	)
	cfg := rig.listeners[0].cfg
	for i := range 5 {
		keepEnded(t, rig.client(), "sweep-old-stream-"+strconv.Itoa(i), 0)
	}
	sweep := newKeptRoleSweep()
	sweepAgain(t, cfg, sweep)

	recreateStream(t, rig.client())
	item := listenerCopy(role, sender, "a copy kept on the stream created again")
	// A keep made while the client still reads the stream as gone is refused; the next is stored.
	waitFor(t, "a copy kept on the stream created again", func() bool {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, err := rig.client().PublishStoredAck(ctx, bus.KeptRoleSubject(role), item, bus.KeptMsgID(item.DedupeKey, role))
		return err == nil
	})
	held := rig.copyOf(role, item.EventID)
	if held.sequence > 5 {
		t.Fatalf("the copy on the stream created again is at %d, want it among the new stream's first, below where the last pass left its walk", held.sequence)
	}
	rig.moveClock(roleKeepWindow + time.Minute)
	sweepAgain(t, cfg, sweep)
	rig.waitDeadLetter(held)
	rig.waitPassed(role, held.sequence)
}

// The sweep's own readings: envoy_role_kept_sweep_walked_total counts the copies its walks read,
// and envoy_role_kept_sweep_hold_age_seconds is the age of the copy its next walk starts at, 0 when
// no copy holds the walk back; a pass whose walk is held at a copy two hours old or older names the
// role whose lane holds it in one WARN line. The lane's cursor is one no read can decode
// (unreadableLaneHead), so each pass holds the walk at its copy; once the cursor reads whole, the
// pass that reads it hands the lane over, which ends the copy, and the pass after that holds the
// walk nowhere.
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
	if age := holdAge(); age < 0 || age >= 60 {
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
