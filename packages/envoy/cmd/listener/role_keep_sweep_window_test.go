package main

// The kept-role sweep's walk of the kept copies: what a pass reads off the wire once an earlier
// pass of its loop has finished the copies before it, and the copies whose lanes a pass cannot say
// are finished, which every later pass of that loop walks again until a handover ends them.

import (
	"context"
	"encoding/json"
	"maps"
	"strconv"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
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
// each and their cursors passed it too, sends one read back of the newest message its start rests
// on (readBackStands), 6 reads of the next kept copy of any role, which the walk alone sends - the 5
// new copies and the one read past them - and reads the head or the cursor of none of the 495 other
// lanes. A sweep that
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
	if second.walks != fresh+1 || second.readBacks != 1 || otherHeads != 0 {
		t.Fatalf("the pass after %d lanes took one more copy each sent %d reads of the next kept copy, %d read backs, and read the heads and cursors of the %d other lanes %d times; want the %d copies and one read past them (%d), one read back, and none of the other lanes",
			fresh, second.walks, second.readBacks, lanes-fresh, otherHeads, fresh, fresh+1)
	}
	if first.readBacks != 0 {
		t.Fatalf("the first pass sent %d read backs, want none: it had no start to read back", first.readBacks)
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

// keepOnNewStream keeps a copy of a message from sender to role on the stream a test has just
// created again, as a listener's keep stores one, and returns it: a keep the client makes while it
// still reads the stream as gone is refused, and the next is stored.
func keepOnNewStream(t *testing.T, rig *hourRig, role, sender, summary string) laneCopy {
	t.Helper()
	item := listenerCopy(role, sender, summary)
	waitFor(t, "a copy kept on the stream created again", func() bool {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, err := rig.client().PublishStoredAck(ctx, bus.KeptRoleSubject(role), item, bus.KeptMsgID(item.DedupeKey, role))
		return err == nil
	})
	return rig.copyOf(role, item.EventID)
}

// streamLastSeq is the last sequence the notification stream stored.
func streamLastSeq(t *testing.T, client *bus.Client) uint64 {
	t.Helper()
	info, err := client.JS().StreamInfo(bus.Stream)
	if err != nil {
		t.Fatalf("read the notification stream: %v", err)
	}
	return info.State.LastSeq
}

// The stream deleted and created again under a running sweep numbers its messages from 1, below
// where the sweep's last pass left its walk: the next pass reads the new stream's identity and walks
// it from its first copy, so a copy kept on the new stream is ended at the end of its hour, with a
// dead letter to its sender. Before the stream goes, a pass walks five copies their cursors have
// passed, so its walk is left past the new stream's first copy; the new stream then stores more
// messages than that before the next pass, so its last sequence is past where the walk was left and
// only the new identity tells the pass the stream is not the one it walked.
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
	held := keepOnNewStream(t, rig, role, sender, "a copy kept on the stream created again")
	for i := range 12 {
		keepEnded(t, rig.client(), "sweep-new-stream-later-"+strconv.Itoa(i), 0)
	}
	if last := streamLastSeq(t, rig.client()); held.sequence >= sweep.from || last+1 < sweep.from {
		t.Fatalf("the copy on the stream created again is at %d and the stream ends at %d, the walk left at %d; want the copy below it and the stream's end past it", held.sequence, last, sweep.from)
	}
	rig.moveClock(roleKeepWindow + time.Minute)
	sweepAgain(t, cfg, sweep)
	rig.waitDeadLetter(held)
	rig.waitPassed(role, held.sequence)
}

// recreateStreamUnderItsIdentity deletes the notification stream, has a listener's start create it
// again, and gives it back the identity it had (bus.StreamIDMetadataKey), as a restore from an older
// snapshot keeps it: the stream numbers its messages from 1 again under the same identity. Every
// program that keeps the stream keeps an identity it finds. It waits until client reads that
// identity again.
func recreateStreamUnderItsIdentity(t *testing.T, client *bus.Client) {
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
	waitFor(t, "the notification stream created again read under its identity "+before, func() bool {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		after, err := client.StreamID(ctx)
		return err == nil && after == before && streamLastSeq(t, client) < 10
	})
}

// A stream whose sequences went back under the same identity - restored from an older snapshot, or
// a one-copy stream that lost its messages - numbers its copies below where the sweep's last pass
// left its walk, and its last sequence is below that start less one: the next pass walks it from its
// first copy, so a copy kept on it is ended at the end of its hour, with a dead letter to its
// sender. Before the stream goes, a pass walks ten copies their cursors have passed.
func TestAWalkStartPastTheStreamsEndUnderTheSameIdentityWalksFromTheFirstCopy(t *testing.T) {
	t.Parallel()
	rig := newHourRig(t)
	const (
		role   = "sweep-restored-stream"
		sender = "ses_sweep_restored_stream_sender"
	)
	cfg := rig.listeners[0].cfg
	for i := range 10 {
		keepEnded(t, rig.client(), "sweep-before-restore-"+strconv.Itoa(i), 0)
	}
	sweep := newKeptRoleSweep()
	sweepAgain(t, cfg, sweep)
	walkedIn := sweep.stream

	recreateStreamUnderItsIdentity(t, rig.client())
	held := keepOnNewStream(t, rig, role, sender, "a copy kept on the stream restored under its identity")
	if last := streamLastSeq(t, rig.client()); last+1 >= sweep.from {
		t.Fatalf("the restored stream ends at %d, the walk left at %d; want the walk's start past the stream's end", last, sweep.from)
	}
	rig.moveClock(roleKeepWindow + time.Minute)
	sweepAgain(t, cfg, sweep)
	if sweep.stream != walkedIn {
		t.Fatalf("the pass read the stream under identity %q, want %q, the identity it walked before", sweep.stream, walkedIn)
	}
	rig.waitDeadLetter(held)
	rig.waitPassed(role, held.sequence)
}

// A stream whose sequences went back under the same identity and that stored past where the
// sweep's last pass left its walk before the next pass: its last sequence is past that start, so
// only the read back of the newest message the walk start rests on (readBackStands) tells the pass that the stream
// is not the one it walked. The next pass walks it from its first copy, so a copy kept on it below
// the old start is ended at the end of its hour, with a dead letter to its sender. Before the stream
// goes, a pass walks ten copies their cursors have passed; after it, the stream stores the copy
// and then more messages than the old start.
func TestARestoredStreamThatGrewPastTheWalkStartIsWalkedFromItsFirstCopy(t *testing.T) {
	t.Parallel()
	rig := newHourRig(t)
	const (
		role   = "sweep-restored-grown"
		sender = "ses_sweep_restored_grown_sender"
	)
	cfg := rig.listeners[0].cfg
	for i := range 10 {
		keepEnded(t, rig.client(), "sweep-before-grown-restore-"+strconv.Itoa(i), 0)
	}
	sweep := newKeptRoleSweep()
	sweepAgain(t, cfg, sweep)
	walkedIn := sweep.stream

	recreateStreamUnderItsIdentity(t, rig.client())
	held := keepOnNewStream(t, rig, role, sender, "a copy kept on the restored stream below the old walk start")
	for i := range 12 {
		keepEnded(t, rig.client(), "sweep-after-grown-restore-"+strconv.Itoa(i), 0)
	}
	if last := streamLastSeq(t, rig.client()); held.sequence >= sweep.from || last+1 < sweep.from {
		t.Fatalf("the copy on the restored stream is at %d and the stream ends at %d, the walk left at %d; want the copy below it and the stream's end past it", held.sequence, last, sweep.from)
	}
	rig.moveClock(roleKeepWindow + time.Minute)
	sweepAgain(t, cfg, sweep)
	if sweep.stream != walkedIn {
		t.Fatalf("the pass read the stream under identity %q, want %q, the identity it walked before", sweep.stream, walkedIn)
	}
	rig.waitDeadLetter(held)
	rig.waitPassed(role, held.sequence)
}

// streamSnapshot is the notification stream as a snapshot holds it: its configuration and state,
// and the data chunks the server sent.
type streamSnapshot struct {
	config, state json.RawMessage
	chunks        [][]byte
}

// snapshotNotificationStream takes a snapshot of the notification stream through the raw
// JetStream API ($JS.API.STREAM.SNAPSHOT), which nats.go does not wrap, acknowledging each chunk.
func snapshotNotificationStream(t *testing.T, conn *natsgo.Conn) streamSnapshot {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	inbox := natsgo.NewInbox()
	chunks, err := conn.SubscribeSync(inbox)
	if err != nil {
		t.Fatalf("snapshot the notification stream: subscribe: %v", err)
	}
	defer func() { _ = chunks.Unsubscribe() }()
	request, _ := json.Marshal(map[string]any{"deliver_subject": inbox, "no_consumers": true})
	answer, err := conn.RequestWithContext(ctx, "$JS.API.STREAM.SNAPSHOT."+bus.Stream, request)
	if err != nil {
		t.Fatalf("snapshot the notification stream: %v", err)
	}
	var started struct {
		Config json.RawMessage `json:"config"`
		State  json.RawMessage `json:"state"`
		Error  *struct {
			Description string `json:"description"`
		} `json:"error"`
	}
	if err := json.Unmarshal(answer.Data, &started); err != nil || started.Error != nil {
		t.Fatalf("snapshot the notification stream: %v %s", err, answer.Data)
	}
	snap := streamSnapshot{config: started.Config, state: started.State}
	for {
		chunk, err := chunks.NextMsgWithContext(ctx)
		if err != nil {
			t.Fatalf("snapshot the notification stream: chunk %d: %v", len(snap.chunks), err)
		}
		if len(chunk.Data) == 0 {
			return snap
		}
		snap.chunks = append(snap.chunks, append([]byte(nil), chunk.Data...))
		if chunk.Reply != "" {
			_ = conn.Publish(chunk.Reply, nil)
		}
	}
}

// restoreNotificationStream deletes the notification stream and restores snap in its place through
// the raw JetStream API ($JS.API.STREAM.RESTORE): the stream as the snapshot held it, its identity
// (bus.StreamIDMetadataKey) and its sequences among it, and none of the messages stored after the
// snapshot. A start or a keeper that creates the stream between the delete and the restore makes
// the restore refuse, so it deletes and asks again, up to five times. It waits until client reads
// the stream again.
func restoreNotificationStream(t *testing.T, client *bus.Client, snap streamSnapshot) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	var deliver string
	for attempt := 1; deliver == ""; attempt++ {
		_ = client.JS().DeleteStream(bus.Stream)
		request, _ := json.Marshal(map[string]any{"config": snap.config, "state": snap.state})
		answer, err := client.Conn.RequestWithContext(ctx, "$JS.API.STREAM.RESTORE."+bus.Stream, request)
		if err != nil {
			t.Fatalf("restore the notification stream: %v", err)
		}
		var started struct {
			DeliverSubject string `json:"deliver_subject"`
			Error          *struct {
				Description string `json:"description"`
			} `json:"error"`
		}
		if err := json.Unmarshal(answer.Data, &started); err != nil || (started.Error != nil && attempt == 5) {
			t.Fatalf("restore the notification stream: %v %s", err, answer.Data)
		}
		deliver = started.DeliverSubject
	}
	for i, chunk := range snap.chunks {
		if _, err := client.Conn.RequestWithContext(ctx, deliver, chunk); err != nil {
			t.Fatalf("restore the notification stream: chunk %d: %v", i, err)
		}
	}
	end, err := client.Conn.RequestWithContext(ctx, deliver, nil)
	if err != nil {
		t.Fatalf("restore the notification stream: end of data: %v", err)
	}
	var done struct {
		Error *struct {
			Description string `json:"description"`
		} `json:"error"`
	}
	if err := json.Unmarshal(end.Data, &done); err != nil || done.Error != nil {
		t.Fatalf("restore the notification stream: the server did not restore the snapshot: %v %s", err, end.Data)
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
	snap := snapshotNotificationStream(t, rig.client().Conn)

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

	var control keptSweepHold
	if left := laneHasCopiesLeft(ctx, harness.config, role, []walkedKeptCopy{finished}, &control); left || control.kept.seq != 0 {
		t.Fatalf("control: the lane whose cursor passed its one walked copy reads left %v and holds %+v, want nothing left and no hold", left, control)
	}
	newer := walkedKeptCopy{seq: stored.Sequence + 1000, stored: time.Now()}
	var hold keptSweepHold
	left := laneHasCopiesLeft(ctx, harness.config, role, []walkedKeptCopy{finished, newer}, &hold)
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
	ack, err := harness.client.PublishStoredAck(ctx, bus.KeptRoleSubject(role), item, bus.KeptMsgID(item.DedupeKey, role))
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
		ack, err := harness.client.PublishStoredAck(ctx, bus.KeptRoleSubject(role), item, bus.KeptMsgID(item.DedupeKey, role))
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
