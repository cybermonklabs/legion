package main

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The role lane withdraws the copy a pinned forward left on the subject of a holder whose session
// has no record, once the role's claim names another session with no takeover record of it, before
// it forwards the message to that successor. Each row's first forward is stored and its
// acknowledgement lost, so the message is pinned to the first holder; the first holder's record is
// then deleted and the role handed to a second session through the role bucket alone, so no
// takeover pass copies the first holder's subject. The withdrawal judges the actual record the
// forward once more meets as its duplicate, with the stream's own store time, never the pending
// envelope (withdrawPinnedCopy):
//
//   - a prompt frame gets exactly one index fact, validated against that stored frame, under the
//     arbitration id a takeover copy of it takes, and no mark on the kept lane; the message then
//     reaches the successor once, the lane keeping it held until that forward stored it;
//   - a frame a kept copy's forward stored first, which carries KeptAt while the pending forward
//     carries none, gets no mark at all and stands as the message's delivery: no reader looks for a
//     withdrawal of it, so a mark would leave its holder's relay and the successor each a copy;
//   - a late frame keeps its existing mark on the kept lane and gets no index fact;
//   - a takeover copy stored first under the frame's arbitration id answers the fact a duplicate,
//     which the lane reads back and judges by the record it names: the copy stands, no fact is
//     stored and the successor gets nothing beside it;
//   - a record stored first under that id that matches the frame's takeover copy in every field
//     but its empty topic is no copied envelope, as the reader holds (takenRoleFrameOutcome): the
//     withdrawal stays unsettled, the message held and pinned, with no fact, no forward to the
//     successor and no move of the role's kept-lane cursor;
//   - a fact that cannot be stored leaves the withdrawal unsettled: the message stays held, pinned,
//     with no keep and no forward to the successor, and is judged again until the fact stores.
func TestPromptWithdrawalWriterPreservesStoredFrameEligibility(t *testing.T) {
	t.Parallel()
	t.Run("prompt frame gets its exact index fact", promptFrameGetsItsExactIndexFact)
	t.Run("stored KeptAt frame gets no mark", storedKeptAtFrameGetsNoMark)
	t.Run("late frame keeps its kept lane mark", lateFrameKeepsItsKeptLaneMark)
	t.Run("takeover copy stored first stands", takeoverCopyStoredFirstStands)
	t.Run("takeover copy without a topic stays unsettled", takeoverCopyWithoutATopicStaysUnsettled)
	t.Run("unsettled fact keeps the message pinned", unsettledFactKeepsTheMessagePinned)
}

// promptWriterGone deletes r's first holder's session record and hands r's role to second
// through the role bucket alone, which writes no takeover record.
func promptWriterGone(t *testing.T, r pinRig, second string) {
	r.deleteSession(t, r.first)
	moveRole(t, r.harness, r.role, second)
}

// firstStoredOn is the first record the stream holds on sessionID's agent subject, with its
// envelope as the listener reads it and the store time every reader judges it by.
func firstStoredOn(t *testing.T, r pinRig, sessionID string) roleStoredFrame {
	t.Helper()
	stored, err := r.harness.client.NextStoredMessage(testwait.Context(t), contracts.LegacyAgentSubject(sessionID), 1)
	if err != nil {
		t.Fatalf("read the first record on %s's subject: %v", sessionID, err)
	}
	frame, err := readRoleFrame(stored.Data)
	if err != nil {
		t.Fatalf("decode the first record on %s's subject: %v", sessionID, err)
	}
	stored.Time = r.harness.config.takeoverFaults.frameStoredAt(stored.Subject, stored.Sequence, stored.Time)
	return roleStoredFrame{frame: frame.envelope(), stored: stored}
}

// indexFactsOf is every record the stream holds on role's withdrawn subtree, in stream order.
func indexFactsOf(t *testing.T, r pinRig, role string) []bus.StoredMessage {
	t.Helper()
	var facts []bus.StoredMessage
	for next := uint64(1); ; {
		stored, err := r.harness.client.NextStoredMessage(testwait.Context(t), withdrawalIndexPrefix+role+".*", next)
		if errors.Is(err, natsgo.ErrMsgNotFound) {
			return facts
		}
		if err != nil {
			t.Fatalf("read role %s's withdrawn subtree from sequence %d: %v", role, next, err)
		}
		facts = append(facts, stored)
		next = stored.Sequence + 1
	}
}

func promptFrameGetsItsExactIndexFact(t *testing.T) {
	t.Parallel()
	const prefix = "prompt_frame_gets_its_exact_index_fact"
	const second = "ses_prompt_writer_fact_second"
	r := newPinRig(t, "prompt-writer-fact", "ses_prompt_writer_fact_first")
	var forwards atomic.Int32
	item := r.deliver(t, "prompt-writer-fact", forwardLosingTheFirstAcknowledgement(r.harness.client, &forwards, func() {
		promptWriterGone(t, r, second)
	}))

	original := firstStoredOn(t, r, r.first)
	if original.frame.EventID != item.EventID || frameStoredLate(original.frame, original.stored.Time) || original.frame.KeptAt != nil {
		t.Fatalf("%s: the setup stored %+v at %s, want the message's prompt frame", prefix, original.frame, original.stored.Time)
	}
	facts := indexFactsOf(t, r, r.role)
	if len(facts) != 1 {
		t.Fatalf("%s: the withdrawn subtree holds %d records, want the one fact of the first holder's frame:\n%s", prefix, len(facts), r.harness.logs.String())
	}
	seq := original.stored.Sequence
	subject, _ := withdrawalIndexSubject(r.role, seq)
	if facts[0].Subject != subject || facts[0].MsgID != takenFrameMsgID(frameForwardKey(original.frame.DedupeKey), r.role, seq) {
		t.Fatalf("%s: the fact is on %s under %q, want %s under the frame's arbitration id %q", prefix, facts[0].Subject, facts[0].MsgID,
			subject, takenFrameMsgID(frameForwardKey(original.frame.DedupeKey), r.role, seq))
	}
	if _, err := decodeWithdrawalFact(facts[0], original.frame, r.role, seq, original.stored.Time); err != nil {
		t.Fatalf("%s: the fact does not validate against the actual stored frame: %v", prefix, err)
	}
	if marks := legacyWithdrawalMarks(t, r.streamOf(t), r.role, item.EventID); marks != 0 {
		t.Fatalf("%s: the kept lane holds %d withdrawal marks of the prompt frame, want none", prefix, marks)
	}
	if atSecond := r.storedFor(t, second); atSecond != 1 {
		t.Fatalf("%s: the successor holds %d copies after the fact, want 1: the lane must keep the message until its replacement stores:\n%s", prefix, atSecond, r.harness.logs.String())
	}
	if got := forwards.Load(); got != 3 {
		t.Fatalf("%s: the lane made %d forwards, want 3: the stored one, the same one once more, and one to the successor", prefix, got)
	}
}

func storedKeptAtFrameGetsNoMark(t *testing.T) {
	t.Parallel()
	const prefix = "stored_KeptAt_frame_gets_no_mark"
	const second = "ses_prompt_writer_kept_second"
	r := newPinRig(t, "prompt-writer-kept", "ses_prompt_writer_kept_first")
	real := startRoleForward(r.harness.client, clock.Real())
	var forwards atomic.Int32
	item := r.deliver(t, "prompt-writer-kept", func(ctx context.Context, subject string, item contracts.Envelope, msgID string, timeout time.Duration, keep bus.Keep, bound holdBound) (func() (bus.StoredAck, error), error) {
		if forwards.Add(1) > 1 {
			return real(ctx, subject, item, msgID, timeout, keep, bound)
		}
		// A kept copy's forward of the same message - a walk's, or another listener's - stored
		// first under the lane's own message id: the frame carries KeptAt, the pending forward none.
		kept := item
		keptAt := time.Now().UnixMilli()
		kept.KeptAt = &keptAt
		wait, err := real(ctx, subject, kept, msgID, timeout, keep, bound)
		if err != nil {
			return nil, err
		}
		return func() (bus.StoredAck, error) {
			if _, err := wait(); err != nil {
				return bus.StoredAck{}, err
			}
			promptWriterGone(t, r, second)
			return bus.StoredAck{}, fmt.Errorf("%w: the acknowledgement was lost", bus.ErrForwardNotStored)
		}, nil
	})

	stored := firstStoredOn(t, r, r.first)
	if stored.frame.EventID != item.EventID || stored.frame.KeptAt == nil || item.KeptAt != nil {
		t.Fatalf("%s: the setup stored %+v for pending %+v, want a KeptAt frame beside a pending forward with none", prefix, stored.frame, item)
	}
	if facts, marks := len(indexFactsOf(t, r, r.role)), legacyWithdrawalMarks(t, r.streamOf(t), r.role, item.EventID); facts != 0 || marks != 0 {
		t.Fatalf("%s: the KeptAt frame got %d index facts and %d kept-lane marks, want none:\n%s", prefix, facts, marks, r.harness.logs.String())
	}
	if atSecond := r.storedFor(t, second); atSecond != 0 {
		t.Fatalf("%s: the successor holds %d copies, want none: the stored KeptAt frame stands as the message's delivery:\n%s", prefix, atSecond, r.harness.logs.String())
	}
	if kept := keptCopiesOf(t, r.streamOf(t), r.role, item.EventID); kept != 0 {
		t.Fatalf("%s: the kept lane holds %d copies, want none", prefix, kept)
	}
	if got := forwards.Load(); got != 2 {
		t.Fatalf("%s: the lane made %d forwards, want 2: the stored one and the same one once more", prefix, got)
	}
}

func lateFrameKeepsItsKeptLaneMark(t *testing.T) {
	t.Parallel()
	const prefix = "late_frame_keeps_its_kept_lane_mark"
	const second = "ses_prompt_writer_late_second"
	r := newPinRig(t, "prompt-writer-late", "ses_prompt_writer_late_first")
	var forwards atomic.Int32
	cfg := r.harness.config
	cfg.forwardRole = forwardLosingTheFirstAcknowledgement(r.harness.client, &forwards, func() {
		promptWriterGone(t, r, second)
	})
	cfg = wireTestRoleForwarder(t, cfg)
	item, msg := laneMessage(t, r.role, "prompt-writer-late")
	item.IssuedAt = time.Now().Add(-lateFrameAge).UnixMilli()
	msg.Data = marshalListenerEnvelope(t, item)
	coreNATSDeliveryHandler(cfg)(msg)
	cfg.roleForwards.settled(t)

	stored := firstStoredOn(t, r, r.first)
	if stored.frame.EventID != item.EventID || !frameStoredLate(stored.frame, stored.stored.Time) {
		t.Fatalf("%s: the setup stored %+v at %s, want the message's late frame", prefix, stored.frame, stored.stored.Time)
	}
	if facts, marks := len(indexFactsOf(t, r, r.role)), legacyWithdrawalMarks(t, r.streamOf(t), r.role, item.EventID); facts != 0 || marks != 1 {
		t.Fatalf("%s: the late frame got %d index facts and %d kept-lane marks, want its one mark on the kept lane:\n%s", prefix, facts, marks, r.harness.logs.String())
	}
	if atSecond := r.storedFor(t, second); atSecond != 1 {
		t.Fatalf("%s: the successor holds %d copies, want 1:\n%s", prefix, atSecond, r.harness.logs.String())
	}
}

func takeoverCopyStoredFirstStands(t *testing.T) {
	t.Parallel()
	const prefix = "takeover_copy_stored_first_stands"
	const second = "ses_prompt_writer_copy_second"
	r := newPinRig(t, "prompt-writer-copy", "ses_prompt_writer_copy_first")
	var forwards atomic.Int32
	item := r.deliver(t, "prompt-writer-copy", forwardLosingTheFirstAcknowledgement(r.harness.client, &forwards, func() {
		promptWriterGone(t, r, second)
		// A takeover pass's, or the former holder's relay's, copy of the frame stores first under
		// the frame's arbitration id.
		stored, err := r.harness.client.NextStoredMessage(testwait.Context(t), contracts.LegacyAgentSubject(r.first), 1)
		if err != nil {
			t.Errorf("%s: read the first holder's frame before its copy: %v", prefix, err)
			return
		}
		frame, err := readRoleFrame(stored.Data)
		if err != nil {
			t.Errorf("%s: decode the first holder's frame before its copy: %v", prefix, err)
			return
		}
		if _, err := keepTakenRoleFrame(testwait.Context(t), r.harness.config, r.role, frame.envelope(), stored.Sequence, stored.Keep); err != nil {
			t.Errorf("%s: store the takeover copy of the frame: %v", prefix, err)
		}
	}))

	if facts, marks := len(indexFactsOf(t, r, r.role)), legacyWithdrawalMarks(t, r.streamOf(t), r.role, item.EventID); facts != 0 || marks != 0 {
		t.Fatalf("%s: the copied frame got %d index facts and %d kept-lane marks, want none: the copy stored first:\n%s", prefix, facts, marks, r.harness.logs.String())
	}
	if kept := keptCopiesOf(t, r.streamOf(t), r.role, item.EventID); kept != 1 {
		t.Fatalf("%s: the kept lane holds %d copies, want the one takeover copy", prefix, kept)
	}
	if atSecond := r.storedFor(t, second); atSecond != 0 {
		t.Fatalf("%s: the successor holds %d copies beside the takeover copy, want none: the copy stands as the message's delivery:\n%s", prefix, atSecond, r.harness.logs.String())
	}
}

func takeoverCopyWithoutATopicStaysUnsettled(t *testing.T) {
	t.Parallel()
	const prefix = "takeover_copy_without_a_topic_stays_unsettled"
	const second = "ses_prompt_writer_topicless_second"
	r := newPinRig(t, "prompt-writer-topicless", "ses_prompt_writer_topicless_first")
	var receipts atomic.Int32
	setTakeoverFaults(t, r.harness.config, takeoverFaultSet{keptMarkRead: func(role string, _ uint64) error {
		if role == r.role {
			receipts.Add(1)
		}
		return nil
	}})
	var copied atomic.Uint64
	var forwards atomic.Int32
	cfg := r.harness.config
	cfg.forwardRole = forwardLosingTheFirstAcknowledgement(r.harness.client, &forwards, func() {
		promptWriterGone(t, r, second)
		// The takeover copy keepTakenRoleFrame stores, but with no topic, stores first under the
		// frame's arbitration id; the frame's role mark still names the role.
		stored, err := r.harness.client.NextStoredMessage(testwait.Context(t), contracts.LegacyAgentSubject(r.first), 1)
		if err != nil {
			t.Errorf("%s: read the first holder's frame before its copy: %v", prefix, err)
			return
		}
		frame, err := readRoleFrame(stored.Data)
		if err != nil {
			t.Errorf("%s: decode the first holder's frame before its copy: %v", prefix, err)
			return
		}
		topicless := frame.envelope()
		topicless.Topic = ""
		if role := storedFrameRole(topicless, ""); role != r.role {
			t.Errorf("%s: the copy without a topic names role %q, want %s by its role mark, so that it differs from the takeover copy in its topic alone", prefix, role, r.role)
			return
		}
		ack, err := keepTakenRoleFrame(testwait.Context(t), r.harness.config, r.role, topicless, stored.Sequence, stored.Keep)
		if err != nil {
			t.Errorf("%s: store the copy without a topic: %v", prefix, err)
			return
		}
		copied.Store(ack.Sequence)
	})
	cfg = wireTestRoleForwarder(t, cfg)
	item, msg := laneMessage(t, r.role, "prompt-writer-topicless")
	item.Role = r.role
	msg.Data = marshalListenerEnvelope(t, item)
	coreNATSDeliveryHandler(cfg)(msg)
	// A second read of the record the fact's duplicate names is the message's next judgement, so
	// the message was held, not ended, after the first.
	testwait.Until(t, prefix+": a second judgement of the frame's withdrawal, or the lane's end of the message", func() (string, bool) {
		read, held := receipts.Load(), cfg.roleForwards.outstanding()
		return fmt.Sprintf("receipt reads %d, held %d", read, held), read >= 2 || held == 0
	})
	if held := cfg.roleForwards.outstanding(); held != 1 {
		t.Fatalf("%s: the lane holds %d messages after the copy without a topic answered the fact, want the one pinned message: such a copy is no copied envelope, so it settles nothing:\n%s", prefix, held, r.harness.logs.String())
	}
	if facts, marks := len(indexFactsOf(t, r, r.role)), legacyWithdrawalMarks(t, r.streamOf(t), r.role, item.EventID); facts != 0 || marks != 0 {
		t.Fatalf("%s: the frame got %d index facts and %d kept-lane marks, want none: the copy's id answered the fact:\n%s", prefix, facts, marks, r.harness.logs.String())
	}
	if kept := keptCopiesOf(t, r.streamOf(t), r.role, item.EventID); kept != 1 {
		t.Fatalf("%s: the kept lane holds %d copies, want only the copy without a topic", prefix, kept)
	}
	if atSecond := r.storedFor(t, second); atSecond != 0 {
		t.Fatalf("%s: the successor holds %d copies while the withdrawal is unsettled, want none:\n%s", prefix, atSecond, r.harness.logs.String())
	}
	cursor, err := r.harness.client.ReadKeptRoleCursor(testwait.Context(t), r.role)
	if err != nil {
		t.Fatalf("%s: read role %s's kept-lane cursor: %v", prefix, r.role, err)
	}
	if seq := copied.Load(); seq == 0 || cursor.Cursor.Kept >= seq {
		t.Fatalf("%s: role %s's kept-lane cursor is at kept %d with the copy without a topic at %d, want it short of the copy", prefix, r.role, cursor.Cursor.Kept, seq)
	}
}

func unsettledFactKeepsTheMessagePinned(t *testing.T) {
	t.Parallel()
	const prefix = "unsettled_fact_keeps_the_message_pinned"
	const second = "ses_prompt_writer_unsettled_second"
	r := newPinRig(t, "prompt-writer-unsettled", "ses_prompt_writer_unsettled_first")
	var publishes atomic.Int32
	var failing atomic.Bool
	failing.Store(true)
	setTakeoverFaults(t, r.harness.config, takeoverFaultSet{withdrawPublish: func(role string) error {
		if role != r.role {
			return nil
		}
		publishes.Add(1)
		if failing.Load() {
			return errors.New("the withdrawal fact's publish did not answer")
		}
		return nil
	}})
	var forwards atomic.Int32
	cfg := r.harness.config
	cfg.forwardRole = forwardLosingTheFirstAcknowledgement(r.harness.client, &forwards, func() {
		promptWriterGone(t, r, second)
	})
	cfg = wireTestRoleForwarder(t, cfg)
	item, msg := laneMessage(t, r.role, "prompt-writer-unsettled")
	coreNATSDeliveryHandler(cfg)(msg)
	// Each judgement publishes the fact twice; a third publish is the message's next judgement,
	// so the message was held, not ended, after the first.
	testwait.Until(t, prefix+": a second judgement of the frame's withdrawal while its fact cannot be stored", func() (string, bool) {
		made := publishes.Load()
		return fmt.Sprintf("fact publishes %d, held %d", made, cfg.roleForwards.outstanding()), made >= 3
	})
	if held := cfg.roleForwards.outstanding(); held != 1 {
		t.Fatalf("%s: the lane holds %d messages while the fact cannot be stored, want the one pinned message", prefix, held)
	}
	if facts := len(indexFactsOf(t, r, r.role)); facts != 0 {
		t.Fatalf("%s: the withdrawn subtree holds %d records while every publish failed, want none", prefix, facts)
	}
	if atSecond, kept := r.storedFor(t, second), keptCopiesOf(t, r.streamOf(t), r.role, item.EventID); atSecond != 0 || kept != 0 {
		t.Fatalf("%s: the successor holds %d copies and the kept lane %d while the withdrawal is unsettled, want neither beside the possibly read copy", prefix, atSecond, kept)
	}
	failing.Store(false)
	cfg.roleForwards.settled(t)
	if facts := len(indexFactsOf(t, r, r.role)); facts != 1 {
		t.Fatalf("%s: the withdrawn subtree holds %d records once the fact could be stored, want 1:\n%s", prefix, facts, r.harness.logs.String())
	}
	if atSecond := r.storedFor(t, second); atSecond != 1 {
		t.Fatalf("%s: the successor holds %d copies once the fact stored, want 1:\n%s", prefix, atSecond, r.harness.logs.String())
	}
}
