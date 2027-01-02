package main

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	dispatchstore "github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

func writeLegacyCursor(t *testing.T, client *bus.Client, lane keptLane, body string, expected uint64) uint64 {
	t.Helper()
	seq, err := client.PublishCursorAt(testwait.Context(t), lane.cursorSubject(), []byte(body), expected)
	if err != nil {
		t.Fatalf("write role %s's cursor %s over the one at %d: %v", lane.role, body, expected, err)
	}
	return seq
}

func keptNoticesOf(t *testing.T, client *bus.Client, role string) []uint64 {
	t.Helper()
	stored, err := readStored(testwait.Context(t), client, bus.KeptExpiredSubject(role))
	if err != nil {
		t.Fatalf("read role %s's expiry notices: %v", role, err)
	}
	var told []uint64
	for _, message := range stored {
		var notice bus.KeptCopyExpiry
		if err := json.Unmarshal(message.Data, &notice); err != nil {
			t.Fatalf("decode the expiry notice at %d: %v", message.Sequence, err)
		}
		told = append(told, notice.Sequence)
	}
	slices.Sort(told)
	return told
}

func walkDeferredLane(t *testing.T, cfg listenerDeliveryHandlerConfig, lane keptLane, holder string, now func() time.Time) {
	t.Helper()
	ctx := testwait.Context(t)
	head, err := readKeptLaneHead(ctx, cfg.client, lane)
	if err != nil {
		t.Fatalf("read role %s's lane: %v", lane.role, err)
	}
	if _, err := walkKeptRole(ctx, cfg, lane, holder, liveRoleActEntry, head, now, reportsInline); err != nil {
		t.Fatalf("walk role %s's lane: %v", lane.role, err)
	}
}

func TestACopyDeferredInsideAGapLeavesTheRestOfTheGapOwed(t *testing.T) {
	t.Parallel()
	const role, sender = "deferred-in-a-gap", "ses_deferred_in_a_gap_sender"
	b := newBlockedLanes(t, takesAll)
	lane := keptLane{role: role}
	keep := func(words string) uint64 {
		t.Helper()
		item := outboxCopy(role, sender, words)
		ack, err := b.direct.PublishStoredAckKeptFor(testwait.Context(t), bus.KeptRoleSubject(role), item, bus.KeptMsgID(bus.MsgIDKey(item).String(), role), bus.Keep{})
		if err != nil {
			t.Fatalf("keep %q on role %s's lane: %v", words, role, err)
		}
		return ack.Sequence
	}
	first, second, behind := keep("the first event of the gap"), keep("the second event of the gap"), keep("an event behind the gap")
	writeCursor(t, b.direct, role, bus.KeptRoleCursor{Kept: second, Gaps: []bus.KeptGap{{From: first, Through: second}}}, 0)
	finishKeptWalk(t, b.cfg)
	cfg := b.cfg
	cfg.keptScanMax = 8
	var refuse atomic.Bool
	refuse.Store(true)
	publish := cfg.publishExpiryNotice
	cfg.publishExpiryNotice = func(ctx context.Context, notice bus.KeptCopyExpiry) error {
		if refuse.Load() && notice.Sequence == first {
			return bus.ErrPublishDenied
		}
		return publish(ctx, notice)
	}
	later := func() time.Time { return time.Now().Add(roleKeepWindow + time.Minute) }

	walkDeferredLane(t, cfg, lane, "", later)

	cursor := b.cursor(t, role)
	if cursor.Finished(first) || !cursor.Finished(second) || !cursor.Finished(behind) {
		t.Errorf("after the notice of %d was refused the cursor is %+v, want %d still owed and %d and %d done", first, cursor, first, second, behind)
	}
	if told := keptNoticesOf(t, b.direct, role); !slices.Equal(told, []uint64{second, behind}) {
		t.Errorf("after the notice of %d was refused Dispatch was told of %v, want the rest of the gap and the event behind it, %v", first, told, []uint64{second, behind})
	}

	refuse.Store(false)
	walkDeferredLane(t, cfg, lane, "", later)

	if told := keptNoticesOf(t, b.direct, role); !slices.Equal(told, []uint64{first, second, behind}) {
		t.Errorf("once notices can be stored Dispatch was told of %v, want each of %v once", told, []uint64{first, second, behind})
	}
	if cursor := b.cursor(t, role); !cursor.Finished(first) || len(cursor.Gaps) != 0 {
		t.Errorf("once notices can be stored the cursor is %+v, want %d done and no gap", cursor, first)
	}
}

func TestAGapNotedPastADeferredCopyLeavesThatCopyOwed(t *testing.T) {
	t.Parallel()
	const role = "deferred-behind-a-block"
	b := newBlockedLanes(t, takesAll)
	lane := keptLane{role: role}
	owed := storeExpiryOrderCopy(t, testwait.Context(t), b.direct, lane, 61, contracts.ControllerDeliveryRoutine, time.Now())
	b.keep(t, role, "inside")
	inside := streamLastSeq(t, b.direct)
	behind := b.keep(t, role, "behind")
	writeLegacyCursor(t, b.direct, lane, fmt.Sprintf(`{"kept":0,"claiming":0,"progress":{"through":%d,"owed":[{"sequence":%d}]}}`, owed.Sequence, owed.Sequence), 0)
	cfg := b.cfg
	park := cfg.keepPublish
	cfg.keepPublish = func(ctx context.Context, subject string, item contracts.Envelope, key string, keep bus.Keep) (bus.StoredAck, error) {
		if subject == bus.KeptRoleOrdinarySubject(role) {
			return bus.StoredAck{}, bus.ErrPublishDenied
		}
		return park(ctx, subject, item, key, keep)
	}
	b.reads.Block(bus.KeptGap{From: inside, Through: inside})
	b.hold(t, role)

	sweepAgain(t, cfg, newKeptRoleSweep())

	cursor := b.cursor(t, role)
	if !slices.ContainsFunc(cursor.Gaps, func(gap bus.KeptGap) bool { return gap.Holds(inside) }) {
		t.Fatalf("the sweep left the cursor %+v, want a gap over the unreadable message at %d: with none this test shows nothing", cursor, inside)
	}
	if cursor.Finished(owed.Sequence) {
		t.Errorf("the gap noted past the deferred copy at %d left the cursor %+v, which says that copy is done, want it still owed: its parking was refused", owed.Sequence, cursor)
	}
	b.requireHanded(t, "past the block", role, behind)
}

func TestAnUncertainHistoricalCopyInAGapLeavesTheRestOfTheGapOwed(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	rig := newCopiesRig(t)
	client := rig.harness.client
	db := migratedDispatchDatabase(t)
	serveKeptControllerDelivery(t, client, dispatchstore.NewControllerDeliveryGate(db.Pool))
	stream, err := client.HistoricalMailStreamFromLeader(ctx)
	if err != nil {
		t.Fatal(err)
	}
	role := contracts.ControllerRoleToken("kept-custody-in-a-gap")
	lane := keptLane{role: role, keepFor: 5 * time.Minute}
	first := historicalRoleFixture(role)
	firstAck, err := client.JS().Publish(lane.subject(), marshalListenerEnvelope(t, first), nats.Context(ctx))
	if err != nil {
		t.Fatal(err)
	}
	second := first
	second.EventID, second.DedupeKey, second.SourceEventID = "dispatch-50", "dispatch-50", "50"
	secondAck, err := client.JS().Publish(lane.subject(), marshalListenerEnvelope(t, second), nats.Context(ctx))
	if err != nil {
		t.Fatal(err)
	}
	claim, err := json.Marshal(bus.KeptRoleCursor{Kept: secondAck.Sequence, Claiming: firstAck.Sequence, Gaps: []bus.KeptGap{{From: firstAck.Sequence, Through: secondAck.Sequence}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.JS().Publish(lane.cursorSubject(), claim, nats.Context(ctx)); err != nil {
		t.Fatal(err)
	}
	cfg := *rig.deps.delivery
	if cfg.roleKeepDrains == nil {
		cfg.roleKeepDrains = newRoleKeepGuards()
	}
	cfg.keptScanMax = 6
	finishKeptWalk(t, cfg)
	head, err := readKeptLaneHead(ctx, client, lane)
	if err != nil {
		t.Fatal(err)
	}
	afterClaimWindow := func() time.Time { return head.written.Add(bus.KeptRoleClaimWindow + time.Second) }
	if _, err := walkKeptRole(ctx, cfg, lane, "", liveRoleActEntry, head, afterClaimWindow, reportsInline); err != nil {
		t.Fatalf("an uncertain historical claim in a gap must not stop custody of the rest of the gap: %v", err)
	}

	cursor, err := client.ReadKeptRoleCursorAt(ctx, role, lane.cursorSubject())
	if err != nil {
		t.Fatal(err)
	}
	if cursor.Cursor.Finished(firstAck.Sequence) || !cursor.Cursor.Finished(secondAck.Sequence) {
		t.Errorf("the walk left the cursor %+v, want %d still owed and %d done", cursor.Cursor, firstAck.Sequence, secondAck.Sequence)
	}
	for sequence, want := range map[uint64]bool{firstAck.Sequence: false, secondAck.Sequence: true} {
		var quarantined bool
		if err := db.Pool.QueryRow(ctx, `
			select quarantined_at is not null from historical_dispatch_mail
			where stream_id = $1 and stream_sequence = $2`, stream.ID, sequence).Scan(&quarantined); err != nil {
			t.Fatalf("read the custody of the mail at %d: %v", sequence, err)
		}
		if quarantined != want {
			t.Errorf("the mail at %d is quarantined: %t, want %t", sequence, quarantined, want)
		}
	}
}

func TestACopyEndedPastAnOlderListenersProgressLeavesNoForwardUnconfirmed(t *testing.T) {
	t.Parallel()
	const role, sender = "deferred-forward-unconfirmed", "ses_deferred_forward_unconfirmed_sender"
	b := newBlockedLanes(t, takesAll)
	ctx := testwait.Context(t)
	lane := keptLane{role: role}
	owed := storeExpiryOrderCopy(t, ctx, b.direct, lane, 81, contracts.ControllerDeliveryRoutine, time.Now())
	item := outboxCopy(role, sender, "an event whose forward got no answer")
	ack, err := b.direct.PublishStoredAckKeptFor(ctx, bus.KeptRoleSubject(role), item, bus.KeptMsgID(bus.MsgIDKey(item).String(), role), bus.Keep{})
	if err != nil {
		t.Fatal(err)
	}
	forwarded := ack.Sequence
	writeLegacyCursor(t, b.direct, lane, fmt.Sprintf(`{"kept":0,"claiming":0,"forward_unconfirmed":%d,"progress":{"through":%d,"owed":[{"sequence":%d}]}}`,
		forwarded, owed.Sequence, owed.Sequence), 0)

	walkDeferredLane(t, b.cfg, lane, "", func() time.Time { return time.Now().Add(roleKeepWindow + time.Minute) })

	cursor := b.cursor(t, role)
	if told := keptNoticesOf(t, b.direct, role); !slices.Contains(told, forwarded) || !cursor.Finished(forwarded) {
		t.Fatalf("the walk told Dispatch of %v and left the cursor %+v, want the event at %d ended with its notice: with no end this test shows nothing", told, cursor, forwarded)
	}
	if cursor.ForwardUnconfirmed == forwarded {
		t.Errorf("after the event at %d ended the cursor %+v still names its forward as one with no answer", forwarded, cursor)
	}
}

func TestAnUnreadRecordWithProgressGivesNoFinishedCopyOutAgain(t *testing.T) {
	t.Parallel()
	const role = "deferred-under-an-unread-record"
	b := newBlockedLanes(t, takesAll)
	ctx := testwait.Context(t)
	lane := keptLane{role: role}
	b.hold(t, role)
	owed := storeExpiryOrderCopy(t, ctx, b.direct, lane, 71, contracts.ControllerDeliveryRoutine, time.Now())
	done := b.keep(t, role, "done")
	doneAt := streamLastSeq(t, b.direct)
	former := writeLegacyCursor(t, b.direct, lane, fmt.Sprintf(`{"kept":%d,"claiming":0,"progress":{"through":%d,"owed":[{"sequence":%d}]}}`,
		owed.Sequence-1, doneAt, owed.Sequence), 0)
	writeCursor(t, b.direct, role, bus.KeptRoleCursor{Kept: doneAt, Gaps: []bus.KeptGap{{Through: doneAt, Cursor: former}}}, former)
	finishKeptWalk(t, b.cfg)

	walkDeferredLane(t, b.cfg, lane, keptHolderOf(role), time.Now)

	handed := b.handed(role)
	if slices.Contains(handed, done) {
		t.Errorf("the holder has %v, want no %s: the record at %d says it was handed over already", handed, done, former)
	}
	parked, err := readStored(ctx, b.direct, bus.KeptRoleOrdinarySubject(role))
	if err != nil {
		t.Fatal(err)
	}
	reached := slices.ContainsFunc(handed, func(key string) bool { return strings.HasSuffix(key, "dispatch-71") })
	if len(parked) == 0 && !reached {
		t.Errorf("the copy at %d that the record owes reached nobody: the holder has %v and the ordinary lane holds nothing", owed.Sequence, handed)
	}
}
