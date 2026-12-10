package main

import (
	"cmp"
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The sweep's own readings, by the harness's series names for the listener's
// envoy_role_kept_sweep_walked_total, envoy_role_kept_sweep_passes_total and
// envoy_role_kept_sweep_hold_age_seconds, and the line a pass writes when its walk is held at a copy
// two hours old or older.
const (
	sweepWalkedSeries  = "test_role_kept_sweep_walked"
	sweepPassesSeries  = "test_role_kept_sweep_passes"
	sweepHoldAgeSeries = "test_role_kept_sweep_hold_age"
	sweepHeldBackLine  = "listener kept role sweep's walk is held back at a copy two hours old or older"
)

func keepEnded(t *testing.T, client *bus.Client, role string, expected uint64) uint64 {
	t.Helper()
	return writeCursor(t, client, role, bus.KeptRoleCursor{Kept: keepUnended(t, client, role)}, expected)
}

// keepUnended stores a copy on role's default kept lane as a listener's keep stores one, and returns
// its sequence: no cursor passes it until a walk ends it (keepEnded writes the cursor past it too).
func keepUnended(t *testing.T, client *bus.Client, role string) uint64 {
	t.Helper()
	return keepUnendedOn(t, client, keptLane{role: role})
}

// keepUnendedOn stores a copy on lane as a listener's keep stores one (storeKeptRoleCopy): on the
// lane's subject, with the keep headers of the lane's keep time (bus.KeepFor), which a copy on the
// default lane carries none of. It returns the copy's sequence.
func keepUnendedOn(t *testing.T, client *bus.Client, lane keptLane) uint64 {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	item := listenerCopy(lane.role, "", "a copy kept on the role's lane")
	ack, err := client.PublishStoredAckKeptFor(ctx, lane.subject(), item, bus.KeptMsgID(item.DedupeKey, bus.KeptRoleSubject(lane.role)), bus.KeepFor(lane.keepFor, item.DedupeKey))
	if err != nil {
		t.Fatalf("keep a copy on role %s's lane %s: %v", lane.role, lane.subject(), err)
	}
	return ack.Sequence
}

func writeCursor(t *testing.T, client *bus.Client, role string, cursor bus.KeptRoleCursor, expected uint64) uint64 {
	t.Helper()
	return writeCursorOn(t, client, keptLane{role: role}, cursor, expected)
}

// writeCursorOn writes cursor as lane's drain cursor (keptLane.cursorSubject) over the one stored at
// expected, and returns its sequence.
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

// keepUnendedIn stores a copy on lane in project's private form as a listener's keep stores a
// closing or private project's copy (storeKeptRoleCopy, copyAnswer.form): on the private form of
// the lane's subject, under bus.KeptMsgID of the default lane's subject in that form, with the
// keep headers of the lane's keep time, as TestAKeepTimeAskedForAPrivateProjectsRoleStaysInThePrivateForm
// reads them (private_keep_for_test.go). It returns the copy's sequence. project names a project:
// a public copy is keepUnendedOn's.
func keepUnendedIn(t *testing.T, client *bus.Client, lane keptLane, project string) uint64 {
	t.Helper()
	if project == "" {
		t.Fatal("keepUnendedIn keeps a copy in a project's private form, and names no project")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	subject := contracts.PrivateSubject(project, lane.subject())
	item := listenerCopy(lane.role, "", "a copy kept on the role's lane in "+project+"'s form")
	msgID := bus.KeptMsgID(item.DedupeKey, contracts.PrivateSubject(project, bus.KeptRoleSubject(lane.role)))
	ack, err := client.PublishStoredAckKeptFor(ctx, subject, item, msgID, bus.KeepFor(lane.keepFor, item.DedupeKey))
	if err != nil {
		t.Fatalf("keep a copy on role %s's lane %s: %v", lane.role, subject, err)
	}
	return ack.Sequence
}

// writeCursorIn writes cursor as lane's drain cursor in project's private form, the form a walk of
// a private project's role writes it in (openLaneCursor, roleForm), over the one stored at expected
// on that subject, and returns its sequence. project names a project: a public cursor is
// writeCursorOn's.
func writeCursorIn(t *testing.T, client *bus.Client, lane keptLane, project string, cursor bus.KeptRoleCursor, expected uint64) uint64 {
	t.Helper()
	if project == "" {
		t.Fatal("writeCursorIn writes a cursor in a project's private form, and names no project")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	body, err := json.Marshal(cursor)
	if err != nil {
		t.Fatal(err)
	}
	subject := contracts.PrivateSubject(project, lane.cursorSubject())
	seq, err := client.PublishCursorAt(ctx, subject, body, expected)
	if err != nil {
		t.Fatalf("write role %s's drain cursor %+v on %s over the one at %d: %v", lane.role, cursor, subject, expected, err)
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

// The sweep's walk: a pass reads the kept copies from where the last completed pass of its loop
// left off. It reads the newest kept sequence as a bound and reads each copy through that bound.
// It reads the head and cursor of each lane it found there and of no other. The first pass finds
// 500 lanes, each holding one copy its cursor passed, and reads every lane's head and cursor.
// After 5 lanes take one more ended copy each, the next pass sends one read back of the newest
// message its start rests on (readBackStands), one read of the newest kept copy for its bound,
// and 5 reads of the next kept copy of any role. It reads the head or cursor of none of the 495
// other lanes. The control is a sweep that lists every lane the stream holds a copy on and reads each
// one's head and cursor: it sends no such read and reads all 500 lanes' heads and cursors again in
// that pass. The reads are counted off the wire by what each asks for (takeoverWire). A handover's
// passes read a lane's head and cursor as the sweep does, so the row starts none: the keeps are
// stored directly and every lane's cursor has passed its copies, and each pass returns once every
// handover it started has ended (sweepAgain).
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
	t.Logf("the pass after %d lanes took one more ended copy each sent %d bound reads, %d next-copy reads, %d head and cursor reads of those lanes and %d of the other %d", fresh, second.walkBounds, second.walks, freshHeads, otherHeads, lanes-fresh)
	if second.walkBounds != 1 || second.walks != fresh || second.readBacks != 1 || otherHeads != 0 {
		t.Fatalf("the pass sent %d bound reads, %d next-copy reads, %d read backs and %d head and cursor reads of the %d other lanes; want one bound read, %d next-copy reads, one read back and no other lane reads",
			second.walkBounds, second.walks, second.readBacks, otherHeads, lanes-fresh, fresh)
	}
	if first.readBacks != 0 {
		t.Fatalf("the first pass sent %d read backs, want none: it had no start to read back", first.readBacks)
	}
	if freshHeads < 2*fresh {
		t.Fatalf("the pass after %d lanes took one more copy each read those lanes' heads and cursors %d times, want each lane's head and cursor at least once (%d)", fresh, freshHeads, 2*fresh)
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

// A taken role whose copy waits for a live holder holds the walk at that copy. Once the record
// finishes the role is a lane like any other. After the copy's hour ends, the next sweep reads
// the lane and its handover ends the copy with a dead letter to its sender.
// The record names a previous holder whose own subject holds one message to itself, with
// Next past it, as a pass that read to the subject's end leaves a record.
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
// (setupPublishTestClient, bus.ConnectOwningStream), so it numbers its messages from 1 again: under
// a fresh identity (bus.StreamIDMetadataKey), as a start after a hub moved without its stream's
// snapshot creates it, or, with sameIdentity, under the identity it had, as a restore from an older
// snapshot keeps it; every program that keeps the stream keeps an identity it finds. A keeper of a
// running client that creates the stream first does the same. It waits until client reads the new
// identity, or the old one again on a stream that holds fewer than ten messages.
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

// keepOnNewStream keeps a copy of a message from sender to role on the stream a test has just
// created again, as a listener's keep stores one, and returns it: a keep the client makes while it
// still reads the stream as gone is refused, and the next is stored.
func keepOnNewStream(t *testing.T, rig *hourRig, role, sender, summary string) laneCopy {
	t.Helper()
	item := listenerCopy(role, sender, summary)
	waitFor(t, "a copy kept on the stream created again", func() bool {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, err := rig.client().PublishStoredAck(ctx, bus.KeptRoleSubject(role), item, bus.KeptMsgID(item.DedupeKey, bus.KeptRoleSubject(role)))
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

// A stream whose sequences went back under a running sweep - deleted and created again under a new
// identity, or restored from an older snapshot under the identity it had - numbers its copies below
// where the sweep's last pass left its walk: the next pass walks it from its first copy, so a copy
// kept on it is ended at the end of its hour, with a dead letter to its sender. Before the stream
// goes, a pass walks ten copies their cursors have passed. In a grown row the stream then stores
// more messages than that start before the next pass, so its last sequence is past the start. The
// pass tells the stream from the one it walked by its identity, and under the same identity by the
// read back of the newest message the start rests on (readBackStands), which no message at that
// sequence matches.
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

// restoreNotificationStream deletes the notification stream and restores snap in its place
// (testnats.RestoreStream): the stream as the snapshot held it, its identity
// (bus.StreamIDMetadataKey) and its sequences among it, and none of the messages stored after the
// snapshot. A start or a keeper that creates the stream between the delete and the restore makes
// the restore refuse, so it deletes and restores again, up to five times, all within a minute. It
// waits until client reads the stream again.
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

// A restore from a snapshot taken after the copy a walk start was set by, and before a cursor write
// a pass rested on to call an older copy finished, drops that cursor write and the dead letter
// before it, while the start's copy reads back the same: the next pass reads back the newest
// message the start rests on - that cursor write - finds it gone, and walks from the first copy, so
// the older copy gets its dead letter again. The row keeps the older copy, then a copy on a lane
// whose cursor no read can decode, which holds the walk, and takes the snapshot. A pass past the
// older copy's hour ends it with its dead letter (and holds the walk at it, its head read having
// found it left), and the next pass reads its lane's cursor past it and holds the walk at the held
// copy. One more pass walks only the held copy, from the start the cursor write rests behind: the
// message it reads back stays that cursor write, since the start still rests on it. The stream is
// then restored from the snapshot under the same identity.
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
	walkedIn := sweep.stream
	if sweep.from != held.sequence {
		t.Fatalf("the walk starts at %d after the pass that read role %s's cursor past its copy, want %d, the held copy", sweep.from, role, held.sequence)
	}
	sweepAgain(t, cfg, sweep)
	if sweep.mark.seq <= held.sequence {
		t.Errorf("after a pass that walked only the held copy, the message the next pass reads back is at %d, want role %s's cursor past its copy, above the held copy at %d: the start still rests on that cursor write", sweep.mark.seq, role, held.sequence)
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
	if sweep.stream != walkedIn {
		t.Fatalf("the pass read the restored stream under identity %q, want %q", sweep.stream, walkedIn)
	}
	rig.waitDeadLetter(ended)
	rig.waitPassed(role, ended.sequence)
}

// A lane head read answered from older state than the walk read - a stream leader that has not yet
// stored the copy the walk read from the new leader - says the lane holds nothing past its cursor
// while a walked copy is past it: that copy holds the next walk all the same, so the next pass reads
// it again. One test server cannot answer from two states, so the row hands the lane's head read a
// walked copy past everything the lane holds, as such a walk would. The control is the same lane
// with only the copy its cursor passed walked, which holds nothing.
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
	finished := walkedKeptCopy{seq: stored.Sequence, stored: stored.Time}
	lane := keptLane{role: role}

	var control keptSweepHold
	if left := laneHasCopiesLeft(ctx, harness.config, lane, []walkedKeptCopy{finished}, &control); left || control.kept.seq != 0 {
		t.Fatalf("control: the lane whose cursor passed its one walked copy reads left %v and holds %+v, want nothing left and no hold", left, control)
	}
	newer := walkedKeptCopy{seq: stored.Sequence + 1000, stored: time.Now()}
	var hold keptSweepHold
	left := laneHasCopiesLeft(ctx, harness.config, lane, []walkedKeptCopy{finished, newer}, &hold)
	if left {
		t.Fatalf("the lane head read says copies are left, want it to say none: the lane holds nothing past its cursor")
	}
	if hold.kept != newer || hold.role != role || hold.reason != keptSweepHoldLeft {
		t.Fatalf("the walk is held at %+v, want role %s's walked copy at %d past its cursor at %d", hold, role, newer.seq, stored.Sequence)
	}
}

// A stream that carries no identity cannot be told from one created again, so a pass walks it from
// its first copy, and the next pass too, until a program that keeps the stream gives it an identity
// again: the sweep goes on ending copies whose hour ended, rather than stopping. The row's
// listener keeps the stream once an hour, so nothing gives it its identity back within the row.
func TestAStreamWithNoIdentityIsWalkedFromItsFirstCopy(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarnessOn(t, setupPublishTestClient(t, bus.WithKeepInterval(time.Hour)))
	cfg := harness.config
	cfg.now = func() time.Time { return time.Now().Add(2 * time.Hour) }
	const role = "sweep-no-identity"
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	item := listenerCopy(role, "", "a copy kept on a stream with no identity")
	ack, err := harness.client.PublishStoredAck(ctx, bus.KeptRoleSubject(role), item, bus.KeptMsgID(item.DedupeKey, bus.KeptRoleSubject(role)))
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

// The next walk starts at the oldest copy any lane holds it at, whatever order the pass reads the
// lanes in. Three lanes hold it, each with one copy and a cursor no read can decode
// (unreadableLaneHead), stored oldest in the lane the pass reads second, between lanes whose cursors
// passed their copies; so a walk held at the first lane read, or the last, starts past copies a
// held lane has not finished. The second pass walks every copy from the oldest held one on.
func TestTheNextWalkStartsAtTheOldestCopyAnyLaneHoldsItAt(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	keepHeld := func(role string) uint64 {
		t.Helper()
		item := listenerCopy(role, "", "a copy whose lane's cursor no read can decode")
		ack, err := harness.client.PublishStoredAck(ctx, bus.KeptRoleSubject(role), item, bus.KeptMsgID(item.DedupeKey, bus.KeptRoleSubject(role)))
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

// ageOutAfterTheWalk is harness's configuration on a clock 72 hours and one minute ahead of the
// stream's, so every copy is as old as the stream's age limit (bus.streamCfg's MaxAge) and a minute
// more by the clock a pass reads a copy's age by (cfg.now), and whose first pass removes every
// message below sequence below from the stream, oldest first as age removes them, between its walk
// and its lane-head reads: at the pass's read of the takeover records (takenRoles, passRecords,
// holdsConsumerGrant), which comes after walkKeptCopies and before the lane loop. The answer it
// gives that read is no, so the pass reads no takeover record and hands no role over for one. It
// returns the configuration and the flag that says the removal ran, so a pass that never read the
// records cannot pass for one in which the copy left.
func ageOutAfterTheWalk(t *testing.T, harness listenerDeliveryHarness, below uint64) (listenerDeliveryHandlerConfig, *atomic.Bool) {
	t.Helper()
	cfg := harness.config
	cfg.now = func() time.Time { return time.Now().Add(72*time.Hour + time.Minute) }
	aged := &atomic.Bool{}
	cfg.consumerGrant = answeredBy(func(context.Context) bool {
		if aged.CompareAndSwap(false, true) {
			t.Logf("the pass reads the takeover records after its walk and before its lane-head reads: the messages below %d leave the stream, as age removes them", below)
			if err := harness.client.JS().PurgeStream(bus.Stream, &natsgo.StreamPurgeRequest{Sequence: below}); err != nil {
				t.Errorf("remove the messages below %d from the stream, as age removes them: %v", below, err)
			}
		}
		return false
	})
	return cfg, aged
}

// keptCopiesAt is every kept copy the stream holds, on the default lanes (bus.KeptRoleSubject) and
// on the keep-time lanes (bus.KeptRoleForSubjects), each in the public form and in the private form
// of any project (bus.InEitherForm), the families and forms walkKeptCopies reads, in stream order,
// each logged with its role, its lane's subject and its age at now, by the clock a pass reads a
// copy's age by.
func keptCopiesAt(t *testing.T, client *bus.Client, now time.Time) []bus.StoredMessage {
	t.Helper()
	var copies []bus.StoredMessage
	for _, family := range bus.InEitherForm(bus.KeptRoleSubject(">"), bus.KeptRoleForSubjects(">")) {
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

// A kept copy at the stream's age limit (72 hours, bus.streamCfg's MaxAge, under which messages
// leave only by age, oldest first) can be read by a pass's walk (walkKeptCopies) and leave the
// stream before the pass reads its lane's head (laneHasCopiesLeft, readKeptLaneHead). The lane then
// reads the zero cursor - a lane whose every copy left reads as no lane at all, and a lane whose
// cursor left with the copy reads no cursor - so every walked copy of it reads as past its cursor.
// A copy the stream no longer holds holds no walk, since no handover can end it. The pass walks
// every copy first; it then reads the takeover records (takenRoles), where the row removes the
// oldest messages from the stream as age removes them (ageOutAfterTheWalk); and it then reads each
// walked lane's head.
//
// In the first subtest each copy is 72 hours and one minute old by the pass's clock, and the lane's
// cursor, stored after the copy, stays: the pass holds its walk nowhere, and the next pass walks no
// copy, as nothing was stored after the first pass's bound. The other subtests are one row each over
// the role's lanes. A copy is kept on one lane, that lane's cursor passes it, and a newer copy, which
// no cursor passes, is kept on the same lane or on another lane of the role. Each of the two lanes
// is the role's default lane or its two-hour keep-time lane (keptLane.keepFor), in all four
// combinations. The copy and its cursor leave the stream after the walk, and the newer copy stays.
// The walk is held at that newer copy, which the stream holds, and not at the copy that left,
// whichever lane holds either: the pass compares the copies of every lane it holds the walk at, on
// every keep time, with the stream's first sequence (keptSweepHold.leaveOutCopiesThatLeft). The
// hold-age gauge reads the newer copy's age, and the WARN follows that copy's keep window. In the
// first row the pass's clock reads the copies as 72 hours and a minute old. In the others it reads
// them as two and a half hours old, and the stream's removal stands in for their age. That is past
// the two-hour warning age of a copy kept an hour, and short of the three hours of a copy kept two.
//
// The last three rows keep copies, and the cursor that passes the copy that leaves, in PRIV's
// private form, as a listener keeps a private project's (keepUnendedIn, writeCursorIn): every copy
// and the cursor of a PRIV role's lane; a copy and its cursor in the private form with a newer
// public copy on the same lane; and a keep-time lane's copy and its cursor in the private form with
// a newer public copy on the default lane. Each holds the walk at the newer copy as its public row
// does: the walk reads both forms of both families (bus.InEitherForm), a lane's copies in either
// form are one lane in stream order, and the stream's first sequence is the one stream's.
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
		// ahead is how far the pass's clock runs ahead of the copies' store times, and warned
		// whether the pass names the newer copy at WARN at that age, by its keep window.
		ahead  time.Duration
		warned bool
		// goneIn and newerIn are the projects in whose private form the copy that leaves (with the
		// cursor that passes it) and the newer copy are kept, "" for the public form.
		goneIn, newerIn string
	}{
		{name: "the lane's cursor left with it, a newer copy on the lane", role: "sweep-aged-out-cursor", ahead: 72*time.Hour + time.Minute, warned: true},
		{name: "a keep-time lane's cursor left with it, a newer copy on that lane", role: "sweep-aged-out-cursor-for", goneFor: keptFor, newerFor: keptFor, ahead: 2*time.Hour + 30*time.Minute},
		{name: "the default lane's cursor left with it, a newer copy on a keep-time lane", role: "sweep-aged-out-cursor-to-for", newerFor: keptFor, ahead: 2*time.Hour + 30*time.Minute},
		{name: "a keep-time lane's cursor left with it, a newer copy on the default lane", role: "sweep-aged-out-cursor-from-for", goneFor: keptFor, ahead: 2*time.Hour + 30*time.Minute, warned: true},
		{name: "a private project's lane, its cursor left with it, a newer copy on the lane, each in the private form", role: "legion-PRIV-sweep-aged-out-cursor", ahead: 72*time.Hour + time.Minute, warned: true, goneIn: "PRIV", newerIn: "PRIV"},
		{name: "the lane's cursor left with it in the private form, a newer public copy on the lane", role: "legion-PRIV-sweep-aged-out-cursor-mixed", ahead: 72*time.Hour + time.Minute, warned: true, goneIn: "PRIV"},
		{name: "a keep-time lane's cursor left with it in the private form, a newer public copy on the default lane", role: "legion-PRIV-sweep-aged-out-cursor-from-for", goneFor: keptFor, ahead: 2*time.Hour + 30*time.Minute, warned: true, goneIn: "PRIV"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			harness := newListenerDeliveryHarness(t)
			role := row.role
			goneLane, newerLane := keptLane{role: role, keepFor: row.goneFor}, keptLane{role: role, keepFor: row.newerFor}
			goneSubject, goneCursor, newerSubject := goneLane.subject(), goneLane.cursorSubject(), newerLane.subject()
			var gone, cursor, newer uint64
			if row.goneIn == "" {
				gone = keepUnendedOn(t, harness.client, goneLane)
				cursor = writeCursorOn(t, harness.client, goneLane, bus.KeptRoleCursor{Kept: gone}, 0)
			} else {
				goneSubject, goneCursor = contracts.PrivateSubject(row.goneIn, goneSubject), contracts.PrivateSubject(row.goneIn, goneCursor)
				gone = keepUnendedIn(t, harness.client, goneLane, row.goneIn)
				cursor = writeCursorIn(t, harness.client, goneLane, row.goneIn, bus.KeptRoleCursor{Kept: gone}, 0)
			}
			if row.newerIn == "" {
				newer = keepUnendedOn(t, harness.client, newerLane)
			} else {
				newerSubject = contracts.PrivateSubject(row.newerIn, newerSubject)
				newer = keepUnendedIn(t, harness.client, newerLane, row.newerIn)
			}
			keepEnded(t, harness.client, role+"-later", 0)
			cfg, aged := ageOutAfterTheWalk(t, harness, cursor+1)
			cfg.now = func() time.Time { return time.Now().Add(row.ahead) }
			keptCopiesAt(t, harness.client, cfg.now())
			t.Logf("role %s's cursor at %d on %s passes its copy at %d on %s, and both leave the stream after the walk; no cursor passes its copy at %d on %s, which stays", role, cursor, goneCursor, gone, goneSubject, newer, newerSubject)

			sweep := newKeptRoleSweep()
			sweepAgain(t, cfg, sweep)
			if !aged.Load() {
				t.Fatalf("the pass never read the takeover records between its walk and its lane-head reads, so role %s's copy at %d and its cursor never left the stream", role, gone)
			}
			holdAge := counterValue(t, metricsBody(t, harness), sweepHoldAgeSeries)
			t.Logf("the next walk starts at %d, and %s reads %d", sweep.from, sweepHoldAgeSeries, holdAge)
			switch {
			case sweep.from == gone:
				t.Errorf("the next walk starts at %d, role %s's copy on %s that left the stream with its cursor before its lane head read; want %d, its copy on %s no cursor passes, which the stream holds", sweep.from, role, goneSubject, newer, newerSubject)
			case sweep.from != newer:
				t.Errorf("the next walk starts at %d, want %d, role %s's copy on %s no cursor passes, which the stream holds", sweep.from, newer, role, newerSubject)
			}
			if low, high := int64(row.ahead/time.Second), int64((row.ahead+time.Minute)/time.Second); holdAge < low || holdAge >= high {
				t.Errorf("%s is %d after the pass, want the age of role %s's copy at %d on %s by the pass's clock, at least %d and under %d", sweepHoldAgeSeries, holdAge, role, newer, newerSubject, low, high)
			}
			lines := linesIn(harness.logs.String(), sweepHeldBackLine, map[string]any{"role": role})
			for _, line := range lines {
				if line["sequence"] != float64(newer) {
					t.Errorf("the pass logged %v, want every line naming role %s to name its copy at %d, which the stream holds, and none its copy at %d, which left it", line, role, newer, gone)
				}
			}
			switch {
			case row.warned && (len(lines) != 1 || lines[0]["level"] != "WARN"):
				t.Errorf("the pass logged %v naming role %s, want one WARN naming its copy at %d on %s, %s old, past the warning age of its keep window", lines, role, newer, newerSubject, row.ahead)
			case !row.warned && len(lines) != 0:
				t.Errorf("the pass logged %v naming role %s, want no line: its copy at %d on %s is %s old, short of the warning age of its keep window", lines, role, newer, newerSubject, row.ahead)
			}
		})
	}
}

// A copy that left the stream at its age holds no walk on a lane whose cursor the stream still
// holds too, since a stored cursor can stand short of a copy that left: lane R holds copy W, copy X,
// then a cursor written after X that names W as the last copy it finished, so the cursor's own
// sequence is above X and it reads X as past it, then copy Y, which no cursor passes; an ended copy
// of another lane follows. Every copy here is 72 hours and one minute old by the pass's clock. The
// pass walks W, X, Y and the ended copy first; it then reads the takeover records, where W and X
// leave the stream as age removes them while the cursor and Y stay (ageOutAfterTheWalk); and it then
// reads each walked lane's head, which finds R's cursor at W and copies past it. X, which left,
// holds no walk; Y, which the stream holds past the cursor, holds it, and the pass names Y at WARN as
// a copy two hours old or older.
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

// A copy can leave the stream at its age after an earlier lane's head read and before its own, so a
// pass reads the stream's first sequence after its last lane-head read and at no earlier one. The
// pass reads its lanes in order (sweepKeptRoleLanes), lane a before lane b. b's only copy is older
// than a's, no cursor passes either, and an ended copy of a third lane follows them; every copy is
// 72 hours and one minute old by the pass's clock. The pass walks the three copies; it reads a's
// head, which finds a's copy past a cursor of 0; and its read of b's head waits at a proxy
// (testnats.Proxy.Withhold) while b's copy leaves the stream as age removes it. That read then finds
// the lane empty, the zero head (readKeptLaneHead), so b's copy reads as past a cursor of 0 too. The
// copy that left holds no walk: the walk is held at a's copy, which the stream holds, and the pass
// names a's copy at WARN as a copy two hours old or older.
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
	// The read's body is JSON as encoding/json writes it, which may escape characters of the subject.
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

// A lane never drained - a copy kept on it and no cursor message stored - still holds the walk at
// its copy while the stream holds that copy: its head read finds no cursor, and the stream's first
// sequence is at or below the copy, so the copy is one a handover has yet to end. The copy is under
// a minute old by the real clock, inside its hour, so the pass's handover, a walk with no holder,
// leaves it to wait for the role's next live holder; an ended copy of another lane follows it. The
// pass holds the next walk at the copy, and envoy_role_kept_sweep_hold_age_seconds reads its age,
// under a minute.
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

// The sweep names the role whose lane holds its walk at WARN once the copy it is held at is two
// hours old, and not before. The lane's cursor is one no read can decode (unreadableLaneHead), so
// each pass holds the walk at the lane's one copy (keptSweepHoldUnread). The listener's clock is
// held at the copy's stored time and one hour 59 minutes for the first pass, which logs no line and
// sets envoy_role_kept_sweep_hold_age_seconds to the copy's age, 7140 seconds; and at its stored
// time and two hours exactly for the next, which logs one WARN naming the role and the copy and
// sets the gauge to 7200.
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

// sweepPasses is harness's envoy_role_kept_sweep_passes_total: 0 before a pass raised it, as a
// counter writes no sample until it is raised (counterValue's -1).
func sweepPasses(t *testing.T, harness listenerDeliveryHarness) int64 {
	t.Helper()
	return max(0, counterValue(t, metricsBody(t, harness), sweepPassesSeries))
}

// sweepWalkFailedLine is the line a pass writes at WARN when its walk could not read the kept
// copies while its context was live (sweepKeptRoleLanes).
const sweepWalkFailedLine = "listener kept role sweep could not read the kept copies"

// walkLostWithItsConnection is a harness whose client reaches the server through a proxy
// (testnats.StartProxy), with one copy, kept just now on role's lane and passed by its cursor, and
// the state of a sweep loop (keptRoleSweep) whose first pass has returned after its walk failed with
// the pass's context live. That pass walks from the stream's first kept copy: the proxy holds back
// the walk's read of that copy (bus.Client.NextStoredMessage on bus.KeptRoleSubject(">")), and the
// client reconnects in place while the read waits, so the read fails with its connection lost
// (bus.ErrRequestLostWithConnection, which the read's error names as a read made while NATS
// reconnects when the reconnect has not ended yet). The proxy lets the read go only once the pass
// has returned, over the connection the reconnect closed, so no answer reaches the walk. It fails
// the test unless the pass logged at WARN that its walk could not read the kept copies, so a row on
// it cannot pass on a pass that never walked.
func walkLostWithItsConnection(t *testing.T, role string) (listenerDeliveryHarness, *keptRoleSweep) {
	t.Helper()
	proxy := testnats.StartProxy(t, testnats.URL(t))
	harness := newListenerDeliveryHarnessOn(t, setupPublishTestClientOn(t, proxy.URL()))
	kept := keepUnended(t, harness.client, role)
	writeCursor(t, harness.client, role, bus.KeptRoleCursor{Kept: kept}, 0)
	// The read's body is JSON as encoding/json writes it, which writes the subject's ">" as \u003e.
	subject, err := json.Marshal(bus.KeptRoleSubject(">"))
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

// The sweep counts each pass it completes on envoy_role_kept_sweep_passes_total: a pass whose
// bounded walk read to its end and whose context did not end (keptRoleSweep.advance), so a reader
// can tell a sweep that completes its passes from one whose walks only read copies, which
// envoy_role_kept_sweep_walked_total counts either way. Each row runs on a harness of its own, with
// one copy kept just now on a lane whose cursor passed it, so the copy is under a minute old by the
// pass's clock and no pass starts a handover; the first pass of each row's sweep loop walks from
// the stream's first kept copy. A pass whose walk fails - its read of that copy lost with its
// connection while its context is live (walkLostWithItsConnection) - counts none, nor does a pass
// whose context ends at the barrier between its walk and its lane-head reads: its read of the
// takeover records (takenRoles, passRecords, holdsConsumerGrant), which comes after walkKeptCopies
// and before the lane loop. The next completed pass of the loop counts again, with no restart.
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
		cfg.consumerGrant = answeredBy(func(context.Context) bool {
			if barrier.CompareAndSwap(false, true) {
				t.Logf("the pass reads the takeover records after its walk and before its lane-head reads: its context ends here")
			}
			cancel()
			return false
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
