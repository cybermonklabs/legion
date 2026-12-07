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
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// These rows name no symbol this change added, so each builds against the head before it
// (cdcd3a8d77) and fails there for the reason it names.

// pinRig is one listener's role lane over a delivery harness whose role is claimed by first, a
// live session.
type pinRig struct {
	harness listenerDeliveryHarness
	role    string
	first   string
}

func newPinRig(t *testing.T, role, first string) pinRig {
	t.Helper()
	harness := newListenerDeliveryHarness(t)
	if err := harness.sessions.Put(first, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true}); err != nil {
		t.Fatalf("register %s: %v", first, err)
	}
	if _, err := harness.registry.SetRole(first, "test-machine", role, false); err != nil {
		t.Fatalf("claim %s for %s: %v", role, first, err)
	}
	return pinRig{harness: harness, role: role, first: first}
}

// deleteSession removes sessionID's record from the session bucket, as its unregistration does,
// and waits until this listener's cache no longer reads it live, so the next resolution sees it
// gone as the bucket does.
func (r pinRig) deleteSession(t *testing.T, sessionID string) {
	t.Helper()
	sessions, err := r.harness.client.JS().KeyValue(bus.SessionBucket)
	if err != nil {
		t.Errorf("open the session bucket: %v", err)
		return
	}
	if err := sessions.Delete(sessionID); err != nil {
		t.Errorf("delete %s's session record: %v", sessionID, err)
		return
	}
	// The caller may be a stand-in on the lane's own goroutine, so the wait reports rather than
	// ends the test (testwait.InHelper), under the shared wait's bound.
	var state session.State
	if err := testwait.InHelper("pinRig.deleteSession", "the session cache to stop reading "+sessionID+" live after its record was deleted", func() bool {
		_, state = r.harness.sessions.Lookup(sessionID)
		return state != session.Live
	}); err != nil {
		t.Errorf("the session cache still reads %s live after its record was deleted (last read %v): %v", sessionID, state, err)
	}
}

// deleteClaim removes role's claim from the role bucket, as a release with no successor does, so
// the role's claim names no session.
func (r pinRig) deleteClaim(t *testing.T) {
	t.Helper()
	claims, err := r.harness.client.JS().KeyValue(bus.RoleClaimBucket)
	if err != nil {
		t.Errorf("open the role bucket: %v", err)
		return
	}
	if err := claims.Delete(store.RoleClaimKeyOf(r.role)); err != nil {
		t.Errorf("delete %s's claim: %v", r.role, err)
	}
}

// deliver hands one role message to the lane through forward and waits until the lane holds
// nothing, returning the message.
func (r pinRig) deliver(t *testing.T, eventID string, forward func(context.Context, string, contracts.Envelope, string, time.Duration) (func() (bus.StoredAck, error), error)) contracts.Envelope {
	t.Helper()
	cfg := r.harness.config
	cfg.forwardRole = forward
	cfg = wireTestRoleForwarder(t, cfg)
	item := listenerTestEnvelope(contracts.RoleTopicPrefix+r.role, eventID)
	item.Payload = `{"type":"worker-queued"}`
	coreNATSDeliveryHandler(cfg)(&natsgo.Msg{Data: marshalListenerEnvelope(t, item)})
	cfg.roleForwards.settled(t)
	return item
}

// storedFor is how many copies the stream holds on sessionID's agent subject.
func (r pinRig) storedFor(t *testing.T, sessionID string) uint64 {
	t.Helper()
	return storedOnSubjects(t, r.harness.client, contracts.LegacyAgentSubject(sessionID), sessionID)
}

// streamOf is r's stream as the crash rig's reads of it take it (withdrawalMarks, keptCopiesOf):
// they read r's listener client alone.
func (r pinRig) streamOf(t *testing.T) *crashRig {
	return &crashRig{t: t, harness: r.harness}
}

// forwardNotSentFirst is the listener's own forward (startRoleForward), except that the first
// forward is made with its window already spent, so it leaves nothing on the wire and fails with
// the window error a forward the process stalled before its publish meets; before runs first.
func forwardNotSentFirst(client *bus.Client, forwards *atomic.Int32, before func()) func(context.Context, string, contracts.Envelope, string, time.Duration) (func() (bus.StoredAck, error), error) {
	real := startRoleForward(client, clock.Real())
	return func(ctx context.Context, subject string, item contracts.Envelope, msgID string, timeout time.Duration) (func() (bus.StoredAck, error), error) {
		if forwards.Add(1) == 1 {
			before()
			return real(ctx, subject, item, msgID, 0)
		}
		return real(ctx, subject, item, msgID, timeout)
	}
}

// A forward whose window was spent before its publish left nothing on the wire, so the next
// attempt resolves the holder again: the role moved meanwhile to a second session, though the
// first keeps its session record, and the second gets the message. The stream holds no copy for
// the first and one for the second. A lane that pinned the message to the first holder on that
// error forwards it there, where the first holder, which no longer holds the role, gets it.
func TestAForwardThatLeftNothingOnTheWireIsResolvedAgainWhenTheRoleMoves(t *testing.T) {
	t.Parallel()
	const second = "ses_pin_second_alive"
	r := newPinRig(t, "pin-not-sent-moved", "ses_pin_first_alive")
	var forwards atomic.Int32
	r.deliver(t, "pin-not-sent-moved", forwardNotSentFirst(r.harness.client, &forwards, func() {
		moveRole(t, r.harness, r.role, second)
	}))

	if atFirst, atSecond := r.storedFor(t, r.first), r.storedFor(t, second); atFirst != 0 || atSecond != 1 {
		t.Fatalf("the stream holds %d copies for the first holder and %d for the second, want 0 and 1:\n%s", atFirst, atSecond, r.harness.logs.String())
	}
}

// The same forward, its window spent before the publish, while the first holder's session record
// is deleted and a second session claims the role: the next attempt reaches the second holder.
func TestAForwardThatLeftNothingOnTheWireReachesTheNewHolderWhenTheFirstIsGone(t *testing.T) {
	t.Parallel()
	const second = "ses_pin_second_after_gone"
	r := newPinRig(t, "pin-not-sent-gone", "ses_pin_first_gone")
	var forwards atomic.Int32
	r.deliver(t, "pin-not-sent-gone", forwardNotSentFirst(r.harness.client, &forwards, func() {
		r.deleteSession(t, r.first)
		moveRole(t, r.harness, r.role, second)
	}))

	if atFirst, atSecond := r.storedFor(t, r.first), r.storedFor(t, second); atFirst != 0 || atSecond != 1 {
		t.Fatalf("the stream holds %d copies for the first holder and %d for the second, want 0 and 1:\n%s", atFirst, atSecond, r.harness.logs.String())
	}
}

// The hold of a forward whose window was spent before its publish says so on its line, at ERROR
// on the message's first hold: "window_ended_before_publish":true, since nothing was sent and the
// window runs on the listener's own clock, which a loaded machine spends without the listener
// running (TestListenerSIGTERMIsAnOrderedShutdown leaves that line uncounted by the mark). The
// controls are the hold of a forward whose acknowledgement was lost, which was published, and the
// hold of a forward whose wait answered the spent window's text with no mark - a window that ended
// after the publish, as a flush that ran out of it answers: neither line carries the mark, so the
// mark is read off the error's kind, not its text.
func TestTheHoldOfAForwardWhoseWindowEndedBeforeItsPublishSaysSo(t *testing.T) {
	t.Parallel()
	held := func(t *testing.T, r pinRig, item contracts.Envelope) map[string]any {
		t.Helper()
		lines := linesIn(r.harness.logs.String(), roleHeldLine, map[string]any{"event_id": item.EventID})
		if len(lines) != 1 || lines[0]["level"] != "ERROR" {
			t.Fatalf("held lines %v, want one at ERROR:\n%s", lines, r.harness.logs.String())
		}
		return lines[0]
	}

	notSent := newPinRig(t, "pin-window-mark", "ses_pin_window_mark")
	var notSentForwards atomic.Int32
	item := notSent.deliver(t, "pin-window-mark", forwardNotSentFirst(notSent.harness.client, &notSentForwards, func() {}))
	if line := held(t, notSent, item); line["window_ended_before_publish"] != true {
		t.Fatalf("the hold of a forward whose window ended before its publish = %v, want \"window_ended_before_publish\":true", line)
	}

	published := newPinRig(t, "pin-window-unmarked", "ses_pin_window_unmarked")
	var publishedForwards atomic.Int32
	item = published.deliver(t, "pin-window-unmarked", forwardLosingTheFirstAcknowledgement(published.harness.client, &publishedForwards, func() {}))
	if line := held(t, published, item); line["window_ended_before_publish"] != nil {
		t.Fatalf("the hold of a published forward whose acknowledgement was lost = %v, want no window mark", line)
	}

	lateWindow := newPinRig(t, "pin-window-text", "ses_pin_window_text")
	var lateForwards atomic.Int32
	item = lateWindow.deliver(t, "pin-window-text", func(context.Context, string, contracts.Envelope, string, time.Duration) (func() (bus.StoredAck, error), error) {
		if lateForwards.Add(1) > 1 {
			return func() (bus.StoredAck, error) { return bus.StoredAck{}, nil }, nil
		}
		return func() (bus.StoredAck, error) {
			return bus.StoredAck{}, errors.New(`bus: window elapsed before the publish to "agent.x" was flushed`)
		}, nil
	})
	if line := held(t, lateWindow, item); line["window_ended_before_publish"] != nil {
		t.Fatalf("the hold of a forward whose window ended after its publish = %v, want no window mark", line)
	}
}

// A forward the stream stored while its acknowledgement was lost may have been stored, so the
// message is pinned to that holder; but the holder's session record is deleted and a second
// session takes the role in the role bucket, with no claim through the claim route and so no
// takeover record, before the next attempt. A session with no record has no consumer, and no
// takeover pass copies its subject, so the copy there reaches nobody: the same forward is made
// once more, its copy is withdrawn so none can be copied later, the pin is dropped, the holder is
// resolved again, and the second holder gets the message as its one copy. A lane that kept the pin
// forwards to the first holder again, where the stream drops it as the duplicate it is, and the
// message is never read.
func TestAPinnedMessageWhoseHolderIsGoneReachesTheNewHolder(t *testing.T) {
	t.Parallel()
	const second = "ses_pin_second_after_stored"
	r := newPinRig(t, "pin-stored-gone", "ses_pin_first_stored")
	var forwards atomic.Int32
	item := r.deliver(t, "pin-stored-gone", forwardLosingTheFirstAcknowledgement(r.harness.client, &forwards, func() {
		r.deleteSession(t, r.first)
		moveRole(t, r.harness, r.role, second)
	}))

	if atSecond := r.storedFor(t, second); atSecond != 1 {
		t.Fatalf("the stream holds %d copies for the second holder, want 1: the message reached no session that reads it:\n%s", atSecond, r.harness.logs.String())
	}
	if got := forwards.Load(); got != 3 {
		t.Fatalf("the lane made %d forwards, want 3: the stored one, the same one once more, and one to the second holder", got)
	}
	if marks := withdrawalMarks(t, r.streamOf(t), r.role, item.EventID); marks != 1 {
		t.Fatalf("the kept lane holds %d withdrawal marks of the first holder's copy, want 1: a later takeover could copy it:\n%s", marks, r.harness.logs.String())
	}
}

// A message pinned to a holder whose session record is then deleted, with the role's claim then
// released and no session claiming the role after it, is kept on the role's kept lane once, for
// the role's next live holder, under the reason unclaimed. No takeover record exists, so no pass
// copies the first holder's copy now; a successor's claim would write one whose passes copy it
// beside the kept one. So before the pin drops the same forward is made once more, which the
// stream drops as the duplicate it is, and its copy is withdrawn, since the claim names no session
// (decision D): the kept copy is the message's only one. A lane that kept the pin forwards it to the
// first holder's subject again and keeps nothing, so no later holder ever gets it. A claim that
// still names the holder keeps the pin instead
// (TestAHolderWhoseRecordIsLostWhileItKeepsItsClaimReceivesTheMessageOnce).
func TestAPinnedMessageWhoseHolderIsGoneWithNoSuccessorIsKept(t *testing.T) {
	t.Parallel()
	r := newPinRig(t, "pin-stored-gone-alone", "ses_pin_first_alone")
	var forwards atomic.Int32
	item := r.deliver(t, "pin-stored-gone-alone", forwardLosingTheFirstAcknowledgement(r.harness.client, &forwards, func() {
		r.deleteSession(t, r.first)
		r.deleteClaim(t)
	}))

	kept := linesIn(r.harness.logs.String(), "listener kept role message for the role's next holder", map[string]any{"event_id": item.EventID})
	if len(kept) != 1 || kept[0]["reason"] != string(roleKeptUnclaimed) {
		t.Fatalf("kept lines %v, want one naming %s:\n%s", kept, roleKeptUnclaimed, r.harness.logs.String())
	}
	if copies := keptCopiesOf(t, r.streamOf(t), r.role, item.EventID); copies != 1 {
		t.Fatalf("the role's kept lane holds %d copies, want 1", copies)
	}
	if marks := withdrawalMarks(t, r.streamOf(t), r.role, item.EventID); marks != 1 {
		t.Fatalf("the kept lane holds %d withdrawal marks of the first holder's copy, want 1: a successor's takeover could copy it beside the kept one:\n%s",
			marks, r.harness.logs.String())
	}
	if got := forwards.Load(); got != 2 {
		t.Fatalf("the lane made %d forwards, want 2: the first, and the same one once more before the pin drops", got)
	}
}

// The stop's end of a pinned message reads the pinned holder's session record too: the stored
// forward's acknowledgement is lost, the holder's session record is deleted and the role's claim
// released, and the listener stops before the next attempt. The message makes the same forward
// once more, which the stream drops as the duplicate it is; no takeover copies the holder's copy
// and the claim names no session, so it is withdrawn, and the message is kept once on the role's
// kept lane, under held_at_shutdown, for the role's next live holder, as its only copy. A lane that
// kept the pin forwards it to the first holder at the stop and keeps nothing.
func TestAPinnedMessageWhoseHolderIsGoneIsKeptAtTheStop(t *testing.T) {
	// Not parallel: keepHeldNow gives the final forward, withdrawal and keep a shared 1.75 s deadline.
	r := newPinRig(t, "pin-stored-gone-stop", "ses_pin_first_stop")
	var forwards atomic.Int32
	var forwarder *roleForwarder
	cfg := r.harness.config
	cfg.forwardRole = forwardLosingTheFirstAcknowledgement(r.harness.client, &forwards, func() {
		r.deleteSession(t, r.first)
		r.deleteClaim(t)
		forwarder.stopHolding()
	})
	cfg = wireTestRoleForwarder(t, cfg)
	forwarder = cfg.roleForwards
	item := listenerTestEnvelope(contracts.RoleTopicPrefix+r.role, "pin-stored-gone-stop")
	item.Payload = `{"type":"worker-queued"}`
	coreNATSDeliveryHandler(cfg)(&natsgo.Msg{Data: marshalListenerEnvelope(t, item)})
	testwait.Until(t, "the first forward and the stop", func() (string, bool) {
		made, stopped := forwards.Load(), forwarder.stopped()
		return fmt.Sprintf("forwards %d, stopped %t", made, stopped), made == 1 && stopped
	})
	forwarder.keepHeldNow()
	forwarder.settled(t)

	kept := linesIn(r.harness.logs.String(), "listener kept role message for the role's next holder", map[string]any{"event_id": item.EventID})
	if len(kept) != 1 || kept[0]["reason"] != string(roleKeptAtShutdown) {
		t.Fatalf("kept lines %v, want one naming %s:\n%s", kept, roleKeptAtShutdown, r.harness.logs.String())
	}
	if got := forwards.Load(); got != 2 {
		t.Fatalf("the lane made %d forwards, want 2: the first, and the same one once more before the keep", got)
	}
	if marks := withdrawalMarks(t, r.streamOf(t), r.role, item.EventID); marks != 1 {
		t.Fatalf("the kept lane holds %d withdrawal marks of the first holder's copy, want 1:\n%s", marks, r.harness.logs.String())
	}
}
