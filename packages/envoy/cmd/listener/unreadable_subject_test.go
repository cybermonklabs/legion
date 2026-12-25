package main

import (
	"errors"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func unreadableHarness(t *testing.T) (*bustest.UnreadableReads, listenerDeliveryHarness) {
	t.Helper()
	reads := bustest.StartUnreadableReads(t, testnats.URL(t))
	return reads, newListenerDeliveryHarnessOn(t, setupPublishTestClientOn(t, reads.URL()))
}

type unreadableTakeover struct {
	reads    *bustest.UnreadableReads
	harness  listenerDeliveryHarness
	role     string
	previous string
	eventID  string
	first    uint64
}

func newUnreadableTakeover(t *testing.T, name string) *unreadableTakeover {
	t.Helper()
	reads, harness := unreadableHarness(t)
	r := &unreadableTakeover{reads: reads, harness: harness, role: name + "-role", previous: "ses_" + name + "_previous"}
	item := listenerTestEnvelope(contracts.RoleTopicPrefix+r.role, name+"."+id.New())
	ack, err := harness.client.JS().Publish(r.agent(), marshalListenerEnvelope(t, item), natsgo.Context(testwait.Context(t)))
	if err != nil {
		t.Fatalf("store a role message of %s on %s: %v", r.role, r.agent(), err)
	}
	r.eventID, r.first = item.EventID, ack.Sequence
	if _, _, err := harness.registry.SetRole("ses_"+name+"_taker", "test-machine", r.role, false); err != nil {
		t.Fatalf("claim %s: %v", r.role, err)
	}
	return r
}

func (r *unreadableTakeover) agent() string { return contracts.LegacyAgentSubject(r.previous) }

func (r *unreadableTakeover) write(t *testing.T, record bus.TakeoverRecord) bus.StoredTakeoverRecord {
	t.Helper()
	record.Role, record.Previous = r.role, r.previous
	record.ClaimedAt = time.Now().Add(-takeoverRecordLife - 10*time.Minute).UnixMilli()
	if err := r.harness.client.WriteTakeoverRecord(testwait.Context(t), bus.TakeoverSubject(r.role, r.previous, id.New()), record); err != nil {
		t.Fatalf("write the takeover record of %s: %v", r.role, err)
	}
	return r.record(t)
}

func (r *unreadableTakeover) record(t *testing.T) bus.StoredTakeoverRecord {
	t.Helper()
	records, err := r.harness.client.TakeoverRecords(testwait.Context(t), r.role)
	if err != nil || len(records) != 1 {
		t.Fatalf("read the takeover records of %s: %d records, %v; want the one this test wrote", r.role, len(records), err)
	}
	return records[0]
}

func (r *unreadableTakeover) requireNotFinishedOnTheMiss(t *testing.T, stored bus.StoredTakeoverRecord) {
	t.Helper()
	_, err := runTakeoverPass(testwait.Context(t), r.harness.config, stored)
	if r.record(t).Record.Finished {
		t.Fatalf("the takeover record of %s is Finished after a pass whose read of %s answered no message while the stream's leader lists message %d there (the pass answered %v); want it unfinished, so a later pass copies the message",
			r.role, r.agent(), r.first, err)
	}
	if !errors.Is(err, bus.ErrUnreadableSubject) {
		t.Fatalf("the pass answered %v; want bus.ErrUnreadableSubject", err)
	}
	r.reads.Heal()
	if _, err := runTakeoverPasses(testwait.Context(t), r.harness.config, []bus.StoredTakeoverRecord{r.record(t)}); err != nil {
		t.Fatalf("run the record's passes once the leader reads %s again: %v", r.agent(), err)
	}
	if copies := copiesOf(storedEnvelopes(t, r.harness.client, bus.KeptRoleSubject(r.role)), r.eventID); copies != 1 {
		t.Fatalf("role %s's kept lane holds %d copies of message %s once the leader reads %s again; want 1:\n%s", r.role, copies, r.eventID, r.agent(), r.harness.logs.String())
	}
	if !r.record(t).Record.Finished {
		t.Fatalf("the takeover record of %s is unfinished after the pass that copied its last message", r.role)
	}
}

// The takeover pass's read of the previous holder's next message (runTakeoverPass's walk) misses
// while the stream's leader lists that message: the pass is not at the subject's end, so the
// record does not become Finished and the message is not lost.
func TestATakeoverPassDoesNotFinishOnAMessageItsLeaderListsButCannotRead(t *testing.T) {
	t.Parallel()
	r := newUnreadableTakeover(t, "unread-next")
	stored := r.write(t, bus.TakeoverRecord{Next: r.first})
	r.reads.Fail(bustest.NextRead, r.agent(), -1)
	r.requireNotFinishedOnTheMiss(t, stored)
}

// The read of the previous holder's last message before a pass of a record whose life is over
// (runTakeoverPass's LastStoredSequence) misses while the leader lists the subject: that is no
// empty subject, so the record does not become Finished before any message is read.
func TestATakeoverPassDoesNotFinishWhenItCannotReadTheEndOfThePreviousSubject(t *testing.T) {
	t.Parallel()
	r := newUnreadableTakeover(t, "unread-end")
	stored := r.write(t, bus.TakeoverRecord{Next: r.first})
	r.reads.Fail(bustest.LastRead, r.agent(), -1)
	r.requireNotFinishedOnTheMiss(t, stored)
}

// A record whose read floor was missed starts at the previous holder's first message since its
// base (takeoverStart's FirstStoredMessageSince); a miss of that read while the leader lists the
// message is no empty subject, so the record does not become Finished.
func TestAFloorMissedTakeoverRecordDoesNotFinishOnAFirstMessageItCannotRead(t *testing.T) {
	t.Parallel()
	r := newUnreadableTakeover(t, "unread-since")
	stored := r.write(t, bus.TakeoverRecord{FloorMissed: true})
	r.reads.Fail(bustest.SinceRead, r.agent(), -1)
	r.requireNotFinishedOnTheMiss(t, stored)
}

// A held handover's check for unread mail (handoverUnread) whose read of the replaced session's
// subject misses while the leader lists a message there does not answer "no unread mail": the
// handover-pending alert is raised as for a check that did not finish.
func TestAHeldHandoverRaisesItsAlertWhenItsMailCheckCannotReadTheReplacedSubject(t *testing.T) {
	t.Parallel()
	reads, harness := unreadableHarness(t)
	countHandoversPending(&harness.config, harness.metrics)
	const role, previous, successor = "unread-mail-role", "ses_unread_mail_previous", "ses_unread_mail_successor"
	agent := contracts.LegacyAgentSubject(previous)
	ctx := testwait.Context(t)
	item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, "unread-mail."+id.New())
	if _, err := harness.client.JS().Publish(agent, marshalListenerEnvelope(t, item), natsgo.Context(ctx)); err != nil {
		t.Fatalf("store a role message on %s: %v", agent, err)
	}
	now := time.Now()
	record := bus.TakeoverRecord{Role: role, Previous: previous, ClaimedAt: now.UnixMilli()}
	reads.Fail(bustest.NextRead, agent, -1)
	if err := handoverPending(ctx, harness.config, record, successor, now, now.Add(time.Hour)); err != nil {
		t.Fatalf("hold the handover: %v", err)
	}
	held := handoverPendingRecords(t, harness.logs.String())
	if len(held) != 1 || held[0].MailCheck != mailCheckUnfinished {
		t.Fatalf("the held handover logged %+v; want one line %q with mail_check %q, since the check could not read %s:\n%s", held, heldHandoverLine, mailCheckUnfinished, agent, harness.logs.String())
	}
	if n := handoversPendingOn(t, harness); n != 1 {
		t.Fatalf("the held handover counted %d; want 1", n)
	}
	reads.Heal()
	if err := handoverPending(ctx, harness.config, record, successor, now, now.Add(time.Hour)); err != nil {
		t.Fatalf("hold the handover once the leader reads %s again: %v", agent, err)
	}
	if held := handoverPendingRecords(t, harness.logs.String()); len(held) != 2 || held[1].MailCheck != mailFound {
		t.Fatalf("once the leader reads %s again the held handover logged %+v; want a second line with mail_check %q", agent, held, mailFound)
	}
}

type unreadableDrain struct {
	reads    *bustest.UnreadableReads
	harness  listenerDeliveryHarness
	cfg      listenerDeliveryHandlerConfig
	role     string
	item     contracts.Envelope
	kept     uint64
	forwards chan string
}

func newUnreadableDrain(t *testing.T, name string) *unreadableDrain {
	t.Helper()
	reads := bustest.StartUnreadableReads(t, testnats.URL(t))
	harness, _ := heldSessionHarness(t, setupPublishTestClientOn(t, reads.URL()))
	d := &unreadableDrain{reads: reads, harness: harness, role: name + "-role", forwards: make(chan string, 8)}
	cfg := harness.config
	cfg.forwardRole = inlineForward(func(_ string, item contracts.Envelope, _ string, _ time.Duration) error {
		d.forwards <- item.EventID
		return nil
	})
	d.cfg = wireTestRoleForwarder(t, cfg)
	claimRoleWith(t, harness, "ses_"+name+"_holder", d.role, liveRoleActEntry)
	d.item = listenerTestEnvelope(contracts.RoleTopicPrefix+d.role, name+"."+id.New())
	kept, err := keepRoleMessage(d.cfg, d.role, d.item, bus.Keep{})
	if err != nil {
		t.Fatalf("keep a copy on role %s's lane: %v", d.role, err)
	}
	d.kept = kept.sequence
	return d
}

func (d *unreadableDrain) requireForwardedOnceReadable(t *testing.T) {
	t.Helper()
	clk := clocktest.New(time.Now())
	cfg := d.cfg
	cfg.clock = clk
	ctx, cancel := clk.WithTimeout(testwait.Context(t), 2*roleKeepDrainRetryPause)
	t.Cleanup(cancel)
	ended := startDrain(ctx, cfg, d.role, time.Now)
	if end := endedOrPaused(t, clk, roleKeepDrainRetryPause, ended); !end.paused {
		t.Fatalf("the drain of role %s ended (%v) without forwarding the copy at %d its lane read missed; want it to wait %s and read the lane again:\n%s",
			d.role, end.err, d.kept, roleKeepDrainRetryPause, d.harness.logs.String())
	}
	d.reads.Heal()
	clk.Advance(roleKeepDrainRetryPause)
	if forwarded := testwait.Receive(t, "the copy's forward to the role's holder", d.forwards); forwarded != d.item.EventID {
		t.Fatalf("the drain forwarded event %s, want %s", forwarded, d.item.EventID)
	}
	if err := testwait.Receive(t, "the drain's end", ended); err != nil {
		t.Fatalf("the drain ended with %v once the leader read the lane again", err)
	}
}

// A drain's read of the next copy on a kept lane (walkKeptRole) misses while the leader lists the
// copy: the lane is not drained.
func TestAKeptRoleDrainDoesNotEndDrainedOnACopyItCannotRead(t *testing.T) {
	t.Parallel()
	d := newUnreadableDrain(t, "unread-copy")
	d.reads.Fail(bustest.NextRead, bus.KeptRoleSubject(d.role), -1)
	d.requireForwardedOnceReadable(t)
}

// A read of a kept lane's head (readKeptLaneHead) that misses while the leader lists the lane is
// no empty lane: the head read answers the error, the sweep holds its walk at the lane's copy as
// one whose head it could not read, and a drain waits and reads the lane again.
func TestAKeptLaneWhoseHeadCannotBeReadIsNotSkipped(t *testing.T) {
	t.Parallel()
	d := newUnreadableDrain(t, "unread-head")
	lane := keptLane{role: d.role}
	d.reads.Fail(bustest.LastRead, lane.subject(), -1)
	if head, err := readKeptLaneHead(testwait.Context(t), d.harness.client, lane); !errors.Is(err, bus.ErrUnreadableSubject) {
		t.Fatalf("readKeptLaneHead of a lane whose last copy the leader cannot read = %+v, %v; want bus.ErrUnreadableSubject, not an empty lane", head, err)
	}
	var hold keptSweepHold
	walked := []walkedKeptCopy{{seq: d.kept, stored: time.Now(), window: roleKeepWindow}}
	laneHasCopiesLeft(testwait.Context(t), d.cfg, lane, walked, &hold)
	if hold.kept.seq != d.kept || hold.reason != keptSweepHoldUnread {
		t.Fatalf("the sweep holds its walk at %d for %q; want it held at the lane's copy %d for %q", hold.kept.seq, hold.reason, d.kept, keptSweepHoldUnread)
	}
	d.requireForwardedOnceReadable(t)
}

// The wake scan of a kept lane (keptLaneWakesItsRole) whose read misses while the leader lists a
// copy that wakes the role answers an error, not "no copy wakes the role".
func TestTheWakeScanOfAKeptLaneAnswersAnErrorForACopyItCannotRead(t *testing.T) {
	t.Parallel()
	reads, harness := unreadableHarness(t)
	const role = "unread-wake-role"
	kept, err := keepRoleMessage(harness.config, role, listenerTestEnvelope(contracts.RoleTopicPrefix+role, "unread-wake."+id.New()), bus.Keep{})
	if err != nil {
		t.Fatalf("keep a copy on role %s's lane: %v", role, err)
	}
	lane := keptLane{role: role}
	reads.Fail(bustest.NextRead, lane.subject(), -1)
	wakes, err := keptLaneWakesItsRole(testwait.Context(t), harness.client, lane, kept.sequence, time.Now(), roleKeepScanMax)
	if !errors.Is(err, bus.ErrUnreadableSubject) {
		t.Fatalf("the wake scan of a lane whose copy the leader cannot read = %t, %v; want bus.ErrUnreadableSubject", wakes, err)
	}
	reads.Heal()
	if wakes, err := keptLaneWakesItsRole(testwait.Context(t), harness.client, lane, kept.sequence, time.Now(), roleKeepScanMax); err != nil || !wakes {
		t.Fatalf("the wake scan once the leader reads the lane again = %t, %v; want the copy to wake role %s", wakes, err, role)
	}
}

// The kept-role sweep's read of where the kept copies end (walkKeptCopies's LastStoredSequence)
// misses while the leader lists copies: the sweep does not skip those copies, so its next walk
// still starts at or before them, and walks them once the leader reads them again.
func TestTheKeptRoleSweepDoesNotSkipCopiesWhoseEndItCannotRead(t *testing.T) {
	t.Parallel()
	reads, harness := unreadableHarness(t)
	const skipped, later = "unread-sweep-role", "unread-sweep-later-role"
	first, err := keepRoleMessage(harness.config, skipped, listenerTestEnvelope(contracts.RoleTopicPrefix+skipped, "unread-sweep."+id.New()), bus.Keep{})
	if err != nil {
		t.Fatalf("keep a copy on role %s's lane: %v", skipped, err)
	}
	if _, err := keepRoleMessage(harness.config, later, listenerTestEnvelope(contracts.RoleTopicPrefix+later, "unread-sweep-later."+id.New()), bus.Keep{For: 90 * time.Minute}); err != nil {
		t.Fatalf("keep a copy on role %s's keep-time lane: %v", later, err)
	}
	reads.Fail(bustest.LastRead, bus.KeptRoleSubject(">"), -1)
	sweep := newKeptRoleSweep()
	sweepAgain(t, harness.config, sweep)
	if sweep.from > first.sequence {
		t.Fatalf("after a pass that could not read where role %s's lane ends, the sweep's next walk starts at %d, past that lane's copy at %d:\n%s", skipped, sweep.from, first.sequence, harness.logs.String())
	}
	reads.Heal()
	sweepAgain(t, harness.config, sweep)
	if sweep.from != first.sequence {
		t.Fatalf("once the leader reads the lanes again the sweep's walk rests at %d; want role %s's copy at %d, which no drain has passed:\n%s", sweep.from, skipped, first.sequence, harness.logs.String())
	}
}
