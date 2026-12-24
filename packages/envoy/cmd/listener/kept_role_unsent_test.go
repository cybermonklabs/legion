// What a kept-lane handover does with a call it makes under the role's guard while the listener's
// main connection is down: the call sends nothing and answers the loss at once (bus.WithLockHeld),
// the handover lets the guard go while it waits for the connection, and once the connection is
// back it sends again a cursor write the walk left unsent, takes the guard again and makes every
// other call again. A report of the walk's that publishes waits for the connection off the guard.

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/rolenotice"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A discovery of a role's keep-time lanes made under the role's guard while the listener's main
// connection is down sends nothing and answers the loss at once (bus.Client.KeptRoleForLaneSubjects
// under bus.WithLockHeld), so keptRoleLanes lets the guard go while it waits for the connection,
// and once the connection is back takes the guard again and lists the lanes. The hold cuts the main
// connection and refuses every reconnect before the discovery starts. The row takes the guard while
// the discovery has not returned and the connection is still down, gives it back, and lets the
// connection back. The take of the guard is bounded by lockLetGoBound, every other wait by the
// test's deadline alone, and the discovery's window runs on a fake clock nothing moves.
//
// The control is stored.go with KeptRoleForLaneSubjects' own wait for the connection before its
// request (ensureConnWithContext), which the mark does not shorten: the discovery waits for the
// connection with the guard held, and the row fails at its take of the guard.
func TestAKeptLaneDiscoveryUnderTheGuardLetsItGoWhileTheConnectionIsDown(t *testing.T) {
	t.Parallel()
	hold := testnats.StartReplyHold(t, testnats.URL(t))
	client := setupPublishTestClientOn(t, hold.URL())
	const role = "discovery-guard-down"
	const keepFor = 90 * time.Minute
	ctx := testwait.Context(t)
	if _, err := client.JS().Publish(bus.KeptRoleForSubject(keepFor, role), []byte("copy"), natsgo.Context(ctx)); err != nil {
		t.Fatalf("store a copy on role %s's keep-time lane: %v", role, err)
	}
	guards := newRoleKeepGuards()
	cfg := listenerDeliveryHandlerConfig{client: client, clock: clocktest.New(time.Now()), roleKeepDrains: guards}
	guard := heldKeptRoleGuard(t, guards, role)
	cutMainConnection(t, hold, client)

	discovered := make(chan laneLookupResult, 1)
	go func() {
		lanes, err := keptRoleLanes(bus.WithLockHeld(ctx), cfg, role, guard)
		discovered <- laneLookupResult{lanes, err}
	}()
	requireGuardLetGoWhileDown(t, guards, client, role, discovered)
	hold.Restore()

	got := testwait.Receive(t, "the discovery to list the lanes once the connection was back", discovered)
	want := []keptLane{{role: role}, {role: role, keepFor: keepFor}}
	if got.err != nil || !slices.Equal(got.lanes, want) || !guard.held {
		t.Fatalf("the discovery once the connection was back = %v, %v, holding the guard %t; want %v, no error, and the guard taken again",
			got.lanes, got.err, guard.held, want)
	}
	guard.letGo()
}

// A sweep's handover of a role no session claims, whose resolution of the role's holder is made
// under the role's guard while the listener's main connection is down, sends nothing and answers
// the loss at once (bus.WithLockHeld): the handover lets the guard go while it waits for the
// connection, and once the connection is back it takes the guard again and resolves the holder
// again (keptLaneHandover.pass), finds the role unclaimed, walks the lane to the copy that waits for
// a holder, and the sweep raises the role's wake report (raiseKeptRoleWake). The clock the
// handover's bounds run on (heldResolutionClock) holds the pass at its resolution's bound until the
// hold has cut the main connection and refuses every reconnect, so the resolution is made with the
// connection down; the row takes the guard while the connection is down, gives it back, and lets
// the connection back. The take of the guard is bounded by lockLetGoBound and the row's other
// waits by the test's deadline alone; the handover keeps its own bounds on the real clock.
//
// The control is role_keep_lanes.go's pass going on from that loss as from a resolution that did
// not answer: its walk with no holder stops at the copy, no claim record names a holder, so the
// handover leaves the lane to the role's next claim at WARN, and the sweep raises no wake report;
// the row fails at its read of the report.
func TestASweptResolutionMadeWhileTheConnectionIsDownIsMadeAgainOnceItIsBack(t *testing.T) {
	t.Parallel()
	hold := testnats.StartReplyHold(t, testnats.URL(t))
	client := setupPublishTestClientOn(t, hold.URL())
	harness, _ := heldSessionHarness(t, client)
	const role = "resolution-guard-down"
	item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, role+"-1")
	if _, err := keepRoleMessage(harness.config, role, item, bus.Keep{}); err != nil {
		t.Fatalf("keep the copy; the listener log says why:\n%s", harness.logs.String())
	}
	resolving := &heldResolutionClock{Clock: clock.Real(), armed: make(chan struct{}), resume: make(chan struct{})}
	cfg := harness.config
	cfg.clock = resolving
	ctx := testwait.Context(t)
	passed := make(chan struct{})
	go func() {
		defer close(passed)
		sweepPassEnded(ctx, cfg, newKeptRoleSweep())
	}()
	testwait.Receive(t, "the sweep's handover to arm its resolution of the role's holder", resolving.armed)
	cutMainConnection(t, hold, client)
	close(resolving.resume)
	requireGuardLetGoWhileDown(t, cfg.roleKeepDrains, client, role, passed)
	hold.Restore()
	testwait.Receive(t, "the sweep's pass, with its handover and the wake report behind it, to end once the connection was back", passed)
	logs := harness.logs.String()
	if published := linesIn(logs, hourWakeLine, map[string]any{"role": role}); len(published) != 1 {
		t.Fatalf("the sweep logged %d wake reports of role %s published once the connection was back, want one: the handover resolved the holder again and found the role unclaimed:\n%s", len(published), role, logs)
	}
	if left := linesIn(logs, keptRoleLeftLine, map[string]any{"role": role}); len(left) != 0 {
		t.Fatalf("the handover left role %s's lane to its next claim once the connection was back, want the holder resolved again: %v", role, left)
	}
}

// heldResolutionClock is the real clock, except that the first timeout armed for
// roleKeepHolderBound, a handover's resolution of its role's holder (keptLaneHandover.pass), closes
// armed and returns only once the row closes resume, so the row acts between the handover's read
// of the lane and that resolution.
type heldResolutionClock struct {
	clock.Clock
	once          sync.Once
	armed, resume chan struct{}
}

func (c *heldResolutionClock) WithTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	if d == roleKeepHolderBound() {
		c.once.Do(func() {
			close(c.armed)
			<-c.resume
		})
	}
	return c.Clock.WithTimeout(ctx, d)
}

// A walk whose forward of a kept copy lost its answer with the main connection gives its claim of
// the copy up (roleKeepLaneCursor.release) under the role's guard while that connection is down, so
// the bus refuses the release unsent rather than wait for the connection with the guard held. The
// handover keeps the release (unsentCursorWrite), lets the guard go, waits for the connection and
// sends the release again before it takes the guard again: the cursor claims nothing once the
// connection is back, and the pass after the first pause a failed walk earns
// (roleKeepDrainRetryPause) forwards the copy again, where the walk's own claim would otherwise
// hold the lane for bus.KeptRoleClaimWindow.
//
// The forward goes through the listener's main client (startRoleForward). The hold withholds its
// acknowledgement, and once the PONG of the forward's flush has reached the client too, cuts the
// connection and refuses every reconnect, so the forward answers bus.ErrRequestLostWithConnection
// and the release after it finds the connection down. The row waits until the handover lets the
// guard go, which it does only once the walk has returned, lets the connection back, and reads the
// cursor while the handover waits in its pause on a fake clock nothing else moves; then it moves
// that clock past the pause and requires the copy forwarded a second time and the cursor past it.
//
// The control is role_keep.go's release that logs a write it could not make and leaves the claim:
// the cursor still claims the copy once the connection is back, and the row fails at its read of
// the cursor.
func TestAReleaseTheBusRefusedUnsentIsSentAgainOnceTheConnectionIsBack(t *testing.T) {
	t.Parallel()
	rig := newUnsentWriteRig(t, "unsent-release", func(client *bus.Client, clk *clocktest.Fake) roleForwardStart {
		return startRoleForward(client, clk)
	})
	held := rig.hold.Hold(contracts.LegacyAgentSubject(rig.holder))
	ended := startDrain(testwait.Context(t), rig.cfg, rig.role, time.Now)
	awaitForwardAwaitingItsAcknowledgement(t, held)
	cutMainConnection(t, rig.hold, rig.client)
	requireGuardLetGoWhileDown(t, rig.cfg.roleKeepDrains, rig.client, rig.role, ended)
	rig.hold.Restore()

	awaitHandoverPause(t, rig.clk, roleKeepDrainRetryPause)
	if cursor := rig.cursor(t); cursor.Claiming != 0 || cursor.Kept >= rig.kept.sequence {
		t.Fatalf("role %s's cursor once the connection was back is %+v, want the claim of the copy at %d given up: the release the bus refused unsent was not sent again",
			rig.role, cursor, rig.kept.sequence)
	}
	if forwarded := rig.forwardsMade(); forwarded != 1 {
		t.Fatalf("the walks made %d forwards before the handover's pause ended, want the one whose answer was lost", forwarded)
	}
	rig.clk.Advance(roleKeepDrainRetryPause)
	if err := testwait.Receive(t, "the handover to end once it forwarded the copy again", ended); err != nil {
		t.Fatalf("the handover that forwarded the copy again reported %v, want nothing:\n%s", err, rig.harness.logs.String())
	}
	if forwarded := rig.forwardsMade(); forwarded != 2 {
		t.Fatalf("the walks made %d forwards, want the lost one and the one after the pause", forwarded)
	}
	if cursor := rig.cursor(t); cursor != (bus.KeptRoleCursor{Kept: rig.kept.sequence}) {
		t.Fatalf("role %s's cursor after the handover is %+v, want it kept at the copy at %d with nothing claimed", rig.role, cursor, rig.kept.sequence)
	}
}

// A walk whose forward of a kept copy was acknowledged confirms the copy (roleKeepLaneCursor.confirm)
// under the role's guard; with the main connection down by then, the bus refuses the confirm
// unsent rather than wait for the connection with the guard held. The handover keeps the confirm
// (unsentCursorWrite), lets the guard go, waits for the connection and sends the confirm again
// before it takes the guard again: once the connection is back the cursor stands at the copy with
// nothing claimed, the copy is reported once as forwarded, and the handover ends with nothing to
// report and no second forward, where the walk's own claim would otherwise hold the lane for
// bus.KeptRoleClaimWindow and the next walk would forward the copy again.
//
// The forward stand-in holds the walk once its forward is made; the hold then cuts the connection
// and refuses every reconnect, and the stand-in answers the forward stored. The row waits until the
// handover lets the guard go, lets the connection back, and reads the cursor and the log while the
// handover waits in its pause on a fake clock nothing else moves; then it moves that clock past the
// pause.
//
// The control is role_keep.go's confirm that reads back a write the bus refused unsent: the read
// finds the connection down too, the handover reads the cursor again once the connection is back
// and finds the write not stored, and the row fails at its read of the cursor, which still claims
// the copy.
func TestAConfirmTheBusRefusedUnsentIsSentAgainOnceTheConnectionIsBack(t *testing.T) {
	t.Parallel()
	paused := newPausedForward(t)
	rig := newUnsentWriteRig(t, "unsent-confirm", pausedForwardStart(paused))
	ended := startDrain(testwait.Context(t), rig.cfg, rig.role, time.Now)
	testwait.Receive(t, "the walk's forward of the copy", paused.made)
	cutMainConnection(t, rig.hold, rig.client)
	paused.letGo()
	requireGuardLetGoWhileDown(t, rig.cfg.roleKeepDrains, rig.client, rig.role, ended)
	rig.hold.Restore()

	awaitHandoverPause(t, rig.clk, roleKeepDrainRetryPause)
	if cursor := rig.cursor(t); cursor != (bus.KeptRoleCursor{Kept: rig.kept.sequence}) {
		t.Fatalf("role %s's cursor once the connection was back is %+v, want it kept at the copy at %d with nothing claimed: the confirm the bus refused unsent was not sent again",
			rig.role, cursor, rig.kept.sequence)
	}
	if reported := linesIn(rig.harness.logs.String(), "listener role forwarded", map[string]any{"role": rig.role, "delivery_status": "delivered"}); len(reported) != 1 {
		t.Fatalf("the handover reported the copy forwarded %d times once its confirm landed, want once:\n%s", len(reported), rig.harness.logs.String())
	}
	rig.clk.Advance(roleKeepDrainRetryPause)
	if err := testwait.Receive(t, "the handover to end on a lane with nothing left", ended); err != nil {
		t.Fatalf("the handover whose confirm landed once the connection was back reported %v, want nothing:\n%s", err, rig.harness.logs.String())
	}
	if forwarded := rig.forwardsMade(); forwarded != 1 {
		t.Fatalf("the walks made %d forwards, want the one whose confirm was sent again", forwarded)
	}
}

// A cursor write the bus refused unsent is sent again as soon as the connection is back, before the
// handover takes the role's guard again (keptRoleGuard.awaitReconnect), so the walk's own claim
// holds the lane no longer than the outage, whoever holds the guard by then. In each row another
// caller takes the guard while the handover waits for the connection, and still holds it when the
// connection comes back. The sweep's handover (handOverSweptRole) takes its guard again without a
// wait, so it ends there, and its release, or its confirm, must have landed by then. A keep's
// handover (drainKeptRole) waits for the guard, so its confirm must land while the row holds the
// guard, and the handover goes on once the row gives it back.
//
// The control is role_keep.go's awaitReconnect that takes the guard again before it sends the
// write: the sweep's handover ends with the write not sent, and its rows fail at the read of the
// cursor, which still claims the copy; the keep's row fails at its wait for the cursor.
func TestAnUnsentCursorWriteIsSentAgainBeforeTheGuardIsTakenAgain(t *testing.T) {
	t.Parallel()
	t.Run("sweep_release", func(t *testing.T) {
		t.Parallel()
		rig := newUnsentWriteRig(t, "unsent-release-swept", func(client *bus.Client, clk *clocktest.Fake) roleForwardStart {
			return startRoleForward(client, clk)
		})
		held := rig.hold.Hold(contracts.LegacyAgentSubject(rig.holder))
		ended := rig.startSweptHandover(t)
		awaitForwardAwaitingItsAcknowledgement(t, held)
		cutMainConnection(t, rig.hold, rig.client)
		other := takeGuardLetGoWhileDown(t, rig.cfg.roleKeepDrains, rig.client, rig.role, ended)
		defer other()
		rig.hold.Restore()
		testwait.Receive(t, "the sweep's handover to end, the role's guard held by another caller", ended)
		if cursor := rig.cursor(t); cursor.Claiming != 0 || cursor.Kept >= rig.kept.sequence {
			t.Fatalf("role %s's cursor once the sweep's handover ended is %+v, want the claim of the copy at %d given up: the release the bus refused unsent was not sent before the handover lost the guard",
				rig.role, cursor, rig.kept.sequence)
		}
	})
	t.Run("sweep_confirm", func(t *testing.T) {
		t.Parallel()
		paused := newPausedForward(t)
		rig := newUnsentWriteRig(t, "unsent-confirm-swept", pausedForwardStart(paused))
		ended := rig.startSweptHandover(t)
		testwait.Receive(t, "the walk's forward of the copy", paused.made)
		cutMainConnection(t, rig.hold, rig.client)
		paused.letGo()
		other := takeGuardLetGoWhileDown(t, rig.cfg.roleKeepDrains, rig.client, rig.role, ended)
		defer other()
		rig.hold.Restore()
		testwait.Receive(t, "the sweep's handover to end, the role's guard held by another caller", ended)
		if cursor := rig.cursor(t); cursor != (bus.KeptRoleCursor{Kept: rig.kept.sequence}) {
			t.Fatalf("role %s's cursor once the sweep's handover ended is %+v, want it kept at the copy at %d with nothing claimed: the confirm the bus refused unsent was not sent before the handover lost the guard",
				rig.role, cursor, rig.kept.sequence)
		}
		if reported := linesIn(rig.harness.logs.String(), "listener role forwarded", map[string]any{"role": rig.role, "delivery_status": "delivered"}); len(reported) != 1 {
			t.Fatalf("the handover reported the copy forwarded %d times once its confirm landed, want once:\n%s", len(reported), rig.harness.logs.String())
		}
	})
	t.Run("keep_confirm", func(t *testing.T) {
		t.Parallel()
		paused := newPausedForward(t)
		rig := newUnsentWriteRig(t, "unsent-confirm-guard-held", pausedForwardStart(paused))
		ended := startDrain(testwait.Context(t), rig.cfg, rig.role, time.Now)
		testwait.Receive(t, "the walk's forward of the copy", paused.made)
		cutMainConnection(t, rig.hold, rig.client)
		paused.letGo()
		other := takeGuardLetGoWhileDown(t, rig.cfg.roleKeepDrains, rig.client, rig.role, ended)
		rig.hold.Restore()
		want := bus.KeptRoleCursor{Kept: rig.kept.sequence}
		testwait.Until(t, "the confirm the bus refused unsent to land while another caller holds the role's guard (the last read is the cursor)", func() (bus.KeptRoleCursor, bool) {
			cursor := rig.cursor(t)
			return cursor, cursor == want
		})
		other()
		awaitHandoverPause(t, rig.clk, roleKeepDrainRetryPause)
		rig.clk.Advance(roleKeepDrainRetryPause)
		if err := testwait.Receive(t, "the handover to end on a lane with nothing left", ended); err != nil {
			t.Fatalf("the handover whose confirm landed once the connection was back reported %v, want nothing:\n%s", err, rig.harness.logs.String())
		}
		if forwarded := rig.forwardsMade(); forwarded != 1 {
			t.Fatalf("the walks made %d forwards, want the one whose confirm was sent again", forwarded)
		}
	})
}

// A walk ends a kept copy whose hour has passed by claiming it for its dead letter, publishing the
// dead letter and confirming the copy (endKeptCopyWithPublish). With the main connection down by
// the publish, the bus refuses the publish unsent under the role's guard, so the stream holds
// nothing of it, and the walk gives its claim up (roleKeepLaneCursor.release); that release, refused
// unsent too, is sent again once the connection is back. The cursor then claims nothing while the
// handover waits in the pause its failed walk earned, and the pass after that pause sends the dead
// letter again and ends the copy, where the claim would otherwise hold the lane for
// bus.KeptRoleClaimWindow.
//
// The dead letter goes through a stand-in that holds the walk at its first publish; the hold then
// cuts the connection and refuses every reconnect, and the stand-in makes the listener's publish.
// The row waits until the handover lets the guard go, lets the connection back, and reads the
// cursor while the handover waits in its pause on a fake clock nothing else moves; then it moves
// that clock past the pause.
//
// The control is role_keep.go's endKeptCopyWithPublish that returns a publish the bus refused
// unsent with the claim left where it is: the cursor still claims the copy once the connection is
// back, and the row fails at its read of the cursor.
func TestADeadLetterTheBusRefusedUnsentGivesItsClaimUp(t *testing.T) {
	t.Parallel()
	rig := newUnsentWriteRig(t, "unsent-dead-letter", func(client *bus.Client, clk *clocktest.Fake) roleForwardStart {
		return startRoleForward(client, clk)
	})
	paused := newPausedForward(t)
	var letters atomic.Int32
	publish := rig.cfg.publishDeadLetter
	rig.cfg.publishDeadLetter = func(ctx context.Context, subject string, item contracts.Envelope, msgID string) error {
		if err := paused.forward(int(letters.Add(1))); err != nil {
			return err
		}
		return publish(ctx, subject, item, msgID)
	}
	pastItsHour := func() time.Time { return time.Now().Add(roleKeepWindow + time.Minute) }
	ended := startDrain(testwait.Context(t), rig.cfg, rig.role, pastItsHour)
	testwait.Receive(t, "the walk's publish of the copy's dead letter", paused.made)
	cutMainConnection(t, rig.hold, rig.client)
	paused.letGo()
	requireGuardLetGoWhileDown(t, rig.cfg.roleKeepDrains, rig.client, rig.role, ended)
	rig.hold.Restore()

	awaitHandoverPause(t, rig.clk, roleKeepDrainRetryPause)
	if cursor := rig.cursor(t); cursor.Claiming != 0 || cursor.Kept >= rig.kept.sequence {
		t.Fatalf("role %s's cursor once the connection was back is %+v, want the dead letter's claim of the copy at %d given up: the walk kept the claim of a copy whose dead letter the bus refused unsent",
			rig.role, cursor, rig.kept.sequence)
	}
	rig.clk.Advance(roleKeepDrainRetryPause)
	if err := testwait.Receive(t, "the handover to end once it sent the dead letter again", ended); err != nil {
		t.Fatalf("the handover that sent the dead letter again reported %v, want nothing:\n%s", err, rig.harness.logs.String())
	}
	if cursor := rig.cursor(t); cursor != (bus.KeptRoleCursor{Kept: rig.kept.sequence}) {
		t.Fatalf("role %s's cursor after the handover is %+v, want it kept at the copy at %d with nothing claimed", rig.role, cursor, rig.kept.sequence)
	}
	if stored := linesIn(rig.harness.logs.String(), roleDeadLetterStoredLine, map[string]any{"role": rig.role}); len(stored) != 1 {
		t.Fatalf("the handover reported %d dead letters stored for the copy, want one:\n%s", len(stored), rig.harness.logs.String())
	}
	if sent := letters.Load(); sent != 2 {
		t.Fatalf("the walks published %d dead letters, want the one refused unsent and the one after the pause", sent)
	}
}

// A walk that takes over another writer's claim of a kept copy for a loss (lost) or a recipient's
// refusal (recipient_refused) ends the copy for that reason, with the claim's qualifier of a forward
// that may have reached the holder, whatever the copy's age and whoever holds the role
// (keptTerminalVerdict): with a dead letter to the copy's sender session, or, for a copy Dispatch
// answers for, with an expiry notice that names the reason as its final reason. With the main
// connection down by the publish, the bus refuses the publish unsent under the role's guard, and the
// walk gives its claim up, so the lane is held no longer than the outage (endKeptCopyWithPublish).
// A walk cannot work a loss or a refusal out again from the copy, so the cursor that release writes
// still names the claim's reason and qualifier, and the pass after the handover's pause ends the copy
// again for that reason, with that qualifier, and forwards nothing, though the copy is inside its
// keep window and the role has a live holder.
//
// Each row writes the claim as its writer writes it, read past bus.KeptRoleClaimWindow on the
// walk's clock, which stands at one instant, the time the copy's end is dated by, and holds the
// walk at its first publish, as TestADeadLetterTheBusRefusedUnsentGivesItsClaimUp does. The rows
// cover both reasons, with and without the qualifier, on a sender's copy and on an outbox copy.
//
// The control is role_keep.go's release that gives a loss's or a refusal's claim up as it gives up
// an expiry's, as {kept} or, for a qualified claim, {kept, forward_unconfirmed}: each row fails at
// its read of the cursor that release wrote, and past that read the next walk reads the copy as
// unclaimed or as under a forward's claim, judges it by its age and its holder, and forwards it.
func TestALossOrRefusalWhoseEndTheBusRefusedUnsentIsEndedAgainForItsReason(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		role, claim string
		dispatch    bool
		// reason is the drop the dead letter of a sender's copy is built for, and finalReason what
		// the expiry notice of an outbox copy names.
		reason      rolenotice.Reason
		finalReason string
		forwarded   bool
	}{
		{role: "unsent-lost-session", claim: "lost", reason: rolenotice.Lost},
		{role: "unsent-refused-session", claim: "recipient_refused_unconfirmed", reason: rolenotice.RecipientRefused, forwarded: true},
		{role: "unsent-lost-dispatch", claim: "lost_unconfirmed", dispatch: true, finalReason: "lost", forwarded: true},
		{role: "unsent-refused-dispatch", claim: "recipient_refused", dispatch: true, finalReason: "recipient_refused"},
	} {
		t.Run(row.role, func(t *testing.T) {
			t.Parallel()
			sender := "ses_" + row.role + "_sender"
			item := listenerCopy(row.role, sender, "a message another writer claimed to end")
			if row.dispatch {
				item = outboxCopy(row.role, sender, "an outbox copy another writer claimed to end")
			}
			rig := newUnsentWriteRigKeeping(t, row.role, item, func(client *bus.Client, clk *clocktest.Fake) roleForwardStart {
				return startRoleForward(client, clk)
			})
			claim := fmt.Sprintf(`{"kept":0,"claiming":%d,"dead_letter":%q}`, rig.kept.sequence, row.claim)
			if _, err := rig.client.PublishCursorAt(testwait.Context(t), bus.KeptRoleCursorSubject(row.role), []byte(claim), 0); err != nil {
				t.Fatalf("write the claim %s of role %s's copy: %v", claim, row.role, err)
			}
			paused := newPausedForward(t)
			var publishes atomic.Int32
			if row.dispatch {
				publish := rig.cfg.publishExpiryNotice
				rig.cfg.publishExpiryNotice = func(ctx context.Context, notice bus.KeptCopyExpiry) error {
					if err := paused.forward(int(publishes.Add(1))); err != nil {
						return err
					}
					return publish(ctx, notice)
				}
			} else {
				publish := rig.cfg.publishDeadLetter
				rig.cfg.publishDeadLetter = func(ctx context.Context, subject string, item contracts.Envelope, msgID string) error {
					if err := paused.forward(int(publishes.Add(1))); err != nil {
						return err
					}
					return publish(ctx, subject, item, msgID)
				}
			}
			pastTheClaim := time.Now().Add(bus.KeptRoleClaimWindow + time.Minute)
			ended := startDrain(testwait.Context(t), rig.cfg, row.role, func() time.Time { return pastTheClaim })
			testwait.Receive(t, "the walk's publish of the copy's end", paused.made)
			cutMainConnection(t, rig.hold, rig.client)
			paused.letGo()
			requireGuardLetGoWhileDown(t, rig.cfg.roleKeepDrains, rig.client, row.role, ended)
			rig.hold.Restore()

			awaitHandoverPause(t, rig.clk, roleKeepDrainRetryPause)
			if cursor := rig.cursor(t); cursor != (bus.KeptRoleCursor{Released: rig.kept.sequence, DeadLetter: row.claim}) {
				t.Fatalf("role %s's cursor once the connection was back is %+v, want the copy at %d released with the claim %q: the walk kept the claim of a copy whose end the bus refused unsent, or gave it up without its reason",
					row.role, cursor, rig.kept.sequence, row.claim)
			}
			rig.clk.Advance(roleKeepDrainRetryPause)
			if err := testwait.Receive(t, "the handover to end once it ended the copy again", ended); err != nil {
				t.Fatalf("the handover that ended the copy again reported %v, want nothing:\n%s", err, rig.harness.logs.String())
			}
			if forwarded := rig.forwardsMade(); forwarded != 0 {
				t.Fatalf("the walks made %d forwards of the copy under the claim %q, want none: the pass after the pause judged it by its age and its holder, not by the claim the walk gave up:\n%s",
					forwarded, row.claim, rig.harness.logs.String())
			}
			if sent := publishes.Load(); sent != 2 {
				t.Fatalf("the walks published %d ends of the copy, want the one refused unsent and the one after the pause", sent)
			}
			if cursor := rig.cursor(t); cursor != (bus.KeptRoleCursor{Kept: rig.kept.sequence}) {
				t.Fatalf("role %s's cursor after the handover is %+v, want it kept at the copy at %d with nothing claimed", row.role, cursor, rig.kept.sequence)
			}
			if row.dispatch {
				stored, err := readStored(testwait.Context(t), rig.client, bus.KeptExpiredSubject(row.role))
				if err != nil {
					t.Fatalf("read role %s's expiry notices: %v", row.role, err)
				}
				var notices []bus.KeptCopyExpiry
				for _, message := range stored {
					var notice bus.KeptCopyExpiry
					if err := json.Unmarshal(message.Data, &notice); err != nil {
						t.Fatalf("decode the expiry notice stored at %d: %v", message.Sequence, err)
					}
					notices = append(notices, notice)
				}
				if len(notices) != 1 || notices[0].EventID != rig.kept.item.EventID || notices[0].Sequence != rig.kept.sequence ||
					notices[0].FinalReason != row.finalReason || notices[0].ForwardUnconfirmed != row.forwarded {
					t.Fatalf("role %s's expiry subject holds %+v, want one notice of event %s at %d with final reason %q and forward_unconfirmed %t",
						row.role, notices, rig.kept.item.EventID, rig.kept.sequence, row.finalReason, row.forwarded)
				}
				return
			}
			stored, err := readStored(testwait.Context(t), rig.client, contracts.LegacyAgentSubject(sender))
			if err != nil {
				t.Fatalf("read the sender %s's agent subject: %v", sender, err)
			}
			if len(stored) != 1 {
				t.Fatalf("the sender's subject holds %d messages, want the one dead letter", len(stored))
			}
			var letter contracts.Envelope
			if err := json.Unmarshal(stored[0].Data, &letter); err != nil {
				t.Fatalf("decode the message stored at %d on the sender's subject: %v", stored[0].Sequence, err)
			}
			keptAt, err := rig.client.NextStoredMessage(testwait.Context(t), bus.KeptRoleSubject(row.role), rig.kept.sequence)
			if err != nil {
				t.Fatalf("read role %s's kept copy at %d: %v", row.role, rig.kept.sequence, err)
			}
			drop := rolenotice.Drop{Reason: row.reason, Forwarded: row.forwarded}
			want, msgID := keptRoleDeadLetter(row.role, keptAt, rig.kept.item, pastTheClaim, drop)
			if stored[0].MsgID != msgID || !reflect.DeepEqual(letter, want) {
				t.Fatalf("the sender's subject holds %+v under message id %q, want the dead letter of the drop %+v, %+v under %q",
					letter, stored[0].MsgID, drop, want, msgID)
			}
		})
	}
}

// A walk's forward of a kept copy is made under the handover's context, marked as made under the
// role's guard (bus.WithLockHeld), so a forward made while the listener's main connection is down
// sends nothing and answers the loss at once (bus.Client.StartRequestStoredWithin), as every other
// call of the walk does. The walk gives its claim of the copy up, naming no forward of it the
// stream may hold, and the handover lets the guard go while it waits for the connection, sends that
// release again once the connection is back, and forwards the copy after the pause a failed walk
// earns (roleKeepDrainRetryPause).
//
// The forward goes through the listener's main client (startRoleForward), its window on the rig's
// fake clock, which nothing moves until the row passes the pause. A stand-in holds the walk once it
// has written its claim of the copy and before it makes the forward; the hold then cuts the
// connection and refuses every reconnect, and the stand-in makes the forward. The row takes the
// guard while the connection is down, lets the connection back, and reads the cursor and the
// holder's agent subject while the handover waits in its pause.
//
// The control is startRoleForward that makes the forward under a context of its own, or
// bus.Client's startStoredForward that waits for the connection whatever its context's mark
// (ensureConnWithContext): the forward waits for the connection with the guard held, on a window
// the rig's clock never ends, and the row fails at its take of the guard.
func TestAKeptForwardMadeWhileTheConnectionIsDownLetsTheGuardGo(t *testing.T) {
	t.Parallel()
	paused := newPausedForward(t)
	rig := newUnsentWriteRig(t, "forward-guard-down", func(client *bus.Client, clk *clocktest.Fake) roleForwardStart {
		return forwardOncePaused(paused, startRoleForward(client, clk))
	})
	ended := startDrain(testwait.Context(t), rig.cfg, rig.role, time.Now)
	testwait.Receive(t, "the walk's forward of the copy, its claim of the copy written", paused.made)
	cutMainConnection(t, rig.hold, rig.client)
	paused.letGo()
	requireGuardLetGoWhileDown(t, rig.cfg.roleKeepDrains, rig.client, rig.role, ended)
	rig.hold.Restore()

	awaitHandoverPause(t, rig.clk, roleKeepDrainRetryPause)
	if cursor := rig.cursor(t); cursor.Claiming != 0 || cursor.ForwardUnconfirmed != 0 || cursor.Kept >= rig.kept.sequence {
		t.Fatalf("role %s's cursor once the connection was back is %+v, want the claim of the copy at %d given up with no forward of it unconfirmed: the forward sent nothing",
			rig.role, cursor, rig.kept.sequence)
	}
	if _, err := rig.client.LastStoredMessage(testwait.Context(t), contracts.LegacyAgentSubject(rig.holder)); !errors.Is(err, natsgo.ErrMsgNotFound) {
		t.Fatalf("the holder's agent subject once the connection was back holds a forward or answered %v; want nothing stored: the forward made while the connection was down sent nothing", err)
	}
	rig.clk.Advance(roleKeepDrainRetryPause)
	if err := testwait.Receive(t, "the handover to end once it forwarded the copy again", ended); err != nil {
		t.Fatalf("the handover that forwarded the copy again reported %v, want nothing:\n%s", err, rig.harness.logs.String())
	}
	if forwarded := rig.forwardsMade(); forwarded != 2 {
		t.Fatalf("the walks made %d forwards, want the one made while the connection was down and the one after the pause", forwarded)
	}
	if cursor := rig.cursor(t); cursor != (bus.KeptRoleCursor{Kept: rig.kept.sequence}) {
		t.Fatalf("role %s's cursor after the handover is %+v, want it kept at the copy at %d with nothing claimed", rig.role, cursor, rig.kept.sequence)
	}
}

// A walk whose forward of a kept copy meets the listener's main connection down, with that
// connection down for good, ends with the loss at once (bus.ErrRequestLostWithConnection): the
// forward, made under the walk's marked context (bus.WithLockHeld), sends nothing, and the release
// of the walk's claim of the copy after it is refused unsent too (unsentCursorWrite), naming no
// forward of the copy unconfirmed. The stand-in holds the walk between its claim of the copy and
// its forward until the hold has cut the connection and refuses every reconnect; the row never
// lets the connection back, and waits lockLetGoBound for the walk to return.
//
// The control is a forward made under a context of its own or admitted by a wait for the
// connection (startRoleForward, bus.Client's startStoredForward): the walk waits for the
// connection on the forward's window, on the rig's fake clock that nothing moves, and the row fails
// at its wait for the walk.
func TestAKeptForwardWhoseConnectionStaysDownEndsTheWalkWithTheLoss(t *testing.T) {
	t.Parallel()
	paused := newPausedForward(t)
	rig := newUnsentWriteRig(t, "forward-down-for-good", func(client *bus.Client, clk *clocktest.Fake) roleForwardStart {
		return forwardOncePaused(paused, startRoleForward(client, clk))
	})
	ctx := testwait.Context(t)
	lane := keptLane{role: rig.role}
	head, err := readKeptLaneHead(ctx, rig.client, lane)
	if err != nil {
		t.Fatalf("read role %s's kept lane: %v", rig.role, err)
	}
	type walked struct {
		result roleKeepDrainResult
		err    error
	}
	ended := make(chan walked, 1)
	go func() {
		result, err := walkKeptRole(bus.WithLockHeld(ctx), rig.cfg, lane, rig.holder, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true}, head, time.Now, reportsInline)
		ended <- walked{result, err}
	}()
	testwait.Receive(t, "the walk's forward of the copy, its claim of the copy written", paused.made)
	cutMainConnection(t, rig.hold, rig.client)
	paused.letGo()

	bound, cancel := context.WithTimeout(ctx, lockLetGoBound)
	defer cancel()
	var got walked
	select {
	case got = <-ended:
	case <-bound.Done():
		t.Fatalf("the walk had not returned %s after its forward met the main connection down: it waits for the connection under the role's guard", lockLetGoBound)
	}
	var unsent *unsentCursorWrite
	if !errors.Is(got.err, bus.ErrRequestLostWithConnection) || !bus.RequestUnsent(walkFailure(got.err)) || !errors.As(got.err, &unsent) {
		t.Fatalf("the walk ended with %v, want the forward's loss, unsent, and its release refused unsent", got.err)
	}
	if unsent.cursor != (bus.KeptRoleCursor{Kept: head.cursor.Kept}) || got.result.end != roleKeepDrainFailed || got.result.unconfirmed {
		t.Fatalf("the walk ended as %+v with its release writing %+v; want a failed walk whose release gives the claim up at %d naming no forward unconfirmed",
			got.result, unsent.cursor, head.cursor.Kept)
	}
	if forwarded := rig.forwardsMade(); forwarded != 1 {
		t.Fatalf("the walk made %d forwards, want the one that met the connection down", forwarded)
	}
	if rig.client.Connected() {
		t.Fatal("the main connection read up while the hold still refused every reconnect, so the row cannot tell a walk that ended at the loss from one that waited")
	}
}

// A walk ends a kept copy whose delivery mode the role's live holder does not take with one cursor
// write (roleKeepLaneCursor.end), and its report then answers the copy's sender with the
// delivery_failed exception every forward path gives that refusal (refusedRoleForwardOutcome). The
// report publishes that exception, which waits for the listener's main connection within the
// publish's own bound, so the walk runs it off the role's guard (keptRoleGuard.owe), and the
// handover lets the guard go before it waits for that report. Once the connection is back the
// exception goes out and the handover ends.
//
// The listener's log holds the report at its line, which it writes before it publishes
// (applyDeliveryOutcome), until the hold has cut the main connection and refuses every reconnect:
// the copy's cursor write has landed and its exception's publish meets the connection down. The
// row takes the guard while the connection is down, lets the connection back, and reads the
// exception from a connection of its own.
//
// The control is the walk that runs the copy's report under the guard: the publish waits for the
// connection with the guard held, within a bound on the client's clock the fixture holds, and the
// row fails at its take of the guard.
func TestARefusedKeptCopysExceptionWaitsForTheConnectionOffTheGuard(t *testing.T) {
	t.Parallel()
	const (
		role   = "refusal-guard-down"
		holder = "ses_refusal_guard_down"
	)
	hold := testnats.StartReplyHold(t, testnats.URL(t))
	client := setupPublishTestClientOn(t, hold.URL())
	harness, _ := heldSessionHarness(t, client)
	cfg := harness.config
	cfg.forwardRole = inlineForward(func(string, contracts.Envelope, string, time.Duration) error {
		t.Error("the walk forwarded a copy whose delivery mode the holder does not take")
		return nil
	})
	item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, role+"-1")
	item.Payload = `{"delivery":{"mode":"steer"}}`
	kept, err := keepRoleMessage(cfg, role, item, bus.Keep{})
	if err != nil {
		t.Fatalf("keep the copy; the listener log says why:\n%s", harness.logs.String())
	}
	claimRoleWith(t, harness, holder, role, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true, Capabilities: []string{"btw"}})
	watcher := testnats.Connect(t, testnats.URL(t))
	exceptions, err := watcher.SubscribeSync(bus.ExceptionTopicPrefix + item.Topic)
	if err != nil {
		t.Fatalf("subscribe to role %s's exceptions: %v", role, err)
	}
	if err := watcher.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("flush the exception subscription: %v", err)
	}
	logged := newPausedLine(t, harness.logs, keptRoleRefusalLines.modeUnadvertised)
	cfg.logger = logging.NewWithWriter("test", logged)

	ended := startDrain(testwait.Context(t), cfg, role, time.Now)
	testwait.Receive(t, "the refused copy's report to write its line, its cursor write landed", logged.reached)
	cutMainConnection(t, hold, client)
	logged.letGo()
	requireGuardLetGoWhileDown(t, cfg.roleKeepDrains, client, role, ended)
	hold.Restore()

	if err := testwait.Receive(t, "the handover to end once the copy's exception went out", ended); err != nil {
		t.Fatalf("the handover reported %v, want nothing:\n%s", err, harness.logs.String())
	}
	assertDeliveryException(t, exceptions, item, "delivery_failed")
	logs := harness.logs.String()
	if failed := linesIn(logs, exceptionPublishFailedLine, nil); len(failed) != 0 {
		t.Fatalf("the copy's exception was logged as failed: %v\n%s", failed, logs)
	}
	stored, err := client.ReadKeptRoleCursor(testwait.Context(t), role)
	if err != nil {
		t.Fatalf("read role %s's drain cursor: %v", role, err)
	}
	if stored.Cursor.Kept != kept.sequence || stored.Cursor.Claiming != 0 || stored.Cursor.EndID == "" {
		t.Fatalf("role %s's cursor after the handover is %+v, want it kept at the refused copy at %d by the walk's end write, with nothing claimed", role, stored.Cursor, kept.sequence)
	}
}

// forwardOncePaused is start whose first forward paused holds before it is made (pausedForward),
// so a row acts between a walk's claim of a copy and its forward.
func forwardOncePaused(paused *pausedForward, start roleForwardStart) roleForwardStart {
	var attempts atomic.Int32
	return func(ctx context.Context, subject string, item contracts.Envelope, msgID string, timeout time.Duration, keep bus.Keep) (func() (bus.StoredAck, error), error) {
		if err := paused.forward(int(attempts.Add(1))); err != nil {
			return nil, err
		}
		return start(ctx, subject, item, msgID, timeout, keep)
	}
}

// pausedLine is a listener log that passes every write to logs and holds the first write that
// carries line until the row lets it go (letGo), saying so on reached: a delivery outcome writes
// its line before it publishes its exception (applyDeliveryOutcome), so the row acts between the
// two.
type pausedLine struct {
	logs    io.Writer
	line    []byte
	reached chan struct{}
	proceed chan struct{}
	held    sync.Once
	release sync.Once
}

func newPausedLine(t *testing.T, logs io.Writer, line string) *pausedLine {
	p := &pausedLine{logs: logs, line: []byte(line), reached: make(chan struct{}), proceed: make(chan struct{})}
	t.Cleanup(p.letGo)
	return p
}

func (p *pausedLine) Write(b []byte) (int, error) {
	if bytes.Contains(b, p.line) {
		p.held.Do(func() {
			close(p.reached)
			<-p.proceed
		})
	}
	return p.logs.Write(b)
}

func (p *pausedLine) letGo() { p.release.Do(func() { close(p.proceed) }) }

// unsentWriteRig is a listener whose main client - the one its kept-lane reads, its cursor writes
// and its holder resolution go through - reaches the hub through a hold (testnats.ReplyHold), with
// one copy kept on role's default lane and holder holding role. Its handovers wait their pauses and
// bound their discovery and resolution on clk, a fake only the row moves, and every forward its
// walks make is counted before it is made.
type unsentWriteRig struct {
	hold         *testnats.ReplyHold
	client       *bus.Client
	harness      listenerDeliveryHarness
	cfg          listenerDeliveryHandlerConfig
	clk          *clocktest.Fake
	role, holder string
	kept         keptRoleCopy
	forwards     atomic.Int32
}

// newUnsentWriteRig builds the rig for role, with a copy from a sender of its own, whose forwards go
// through what forward builds on the rig's client and clock.
func newUnsentWriteRig(t *testing.T, role string, forward func(*bus.Client, *clocktest.Fake) roleForwardStart) *unsentWriteRig {
	t.Helper()
	item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, role+"-1")
	item.SourceSession = "ses_" + role + "_sender"
	return newUnsentWriteRigKeeping(t, role, item, forward)
}

// newUnsentWriteRigKeeping is newUnsentWriteRig with item as the copy kept on role's default lane.
func newUnsentWriteRigKeeping(t *testing.T, role string, item contracts.Envelope, forward func(*bus.Client, *clocktest.Fake) roleForwardStart) *unsentWriteRig {
	t.Helper()
	hold := testnats.StartReplyHold(t, testnats.URL(t))
	client := setupPublishTestClientOn(t, hold.URL())
	harness, _ := heldSessionHarness(t, client)
	rig := &unsentWriteRig{hold: hold, client: client, harness: harness, clk: clocktest.New(time.Now()), role: role, holder: "ses_" + role}
	rig.cfg = harness.config
	rig.cfg.clock = rig.clk
	// Kept on the rig's clock, which bounds the keep's publish (roleKeepPublishWindow) on a fake
	// nothing moves, so a loaded machine does not end the rig's setup.
	kept, err := keepRoleMessage(rig.cfg, role, item, bus.Keep{})
	if err != nil {
		t.Fatalf("keep the copy; the listener log says why:\n%s", harness.logs.String())
	}
	rig.kept = kept
	claimRoleWith(t, harness, rig.holder, role, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true})
	start := forward(client, rig.clk)
	rig.cfg.forwardRole = func(ctx context.Context, subject string, item contracts.Envelope, msgID string, timeout time.Duration, keep bus.Keep) (func() (bus.StoredAck, error), error) {
		rig.forwards.Add(1)
		return start(ctx, subject, item, msgID, timeout, keep)
	}
	return rig
}

// pausedForwardStart is the forward a rig's walks make whose first forward paused holds
// (pausedForward).
func pausedForwardStart(paused *pausedForward) func(*bus.Client, *clocktest.Fake) roleForwardStart {
	var attempts atomic.Int32
	return func(*bus.Client, *clocktest.Fake) roleForwardStart {
		return inlineForward(func(string, contracts.Envelope, string, time.Duration) error {
			return paused.forward(int(attempts.Add(1)))
		})
	}
}

// startSweptHandover starts the sweep's handover of the rig's role's default lane
// (handOverSweptRole), under the guard it takes as the sweep does (roleKeepGuards.tryHold), and
// returns the channel that closes once the handover has returned.
func (r *unsentWriteRig) startSweptHandover(t *testing.T) <-chan struct{} {
	t.Helper()
	release, free := r.cfg.roleKeepDrains.tryHold(r.role)
	if !free {
		t.Fatalf("role %s's guard was held before the sweep's handover began", r.role)
	}
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		handOverSweptRole(testwait.Context(t), r.cfg, r.role, nil, []keptLane{{role: r.role}}, release)
	}()
	return ended
}

// forwardsMade is how many forwards the rig's walks have made.
func (r *unsentWriteRig) forwardsMade() int32 { return r.forwards.Load() }

// cursor reads the role's drain cursor.
func (r *unsentWriteRig) cursor(t *testing.T) bus.KeptRoleCursor {
	t.Helper()
	stored, err := r.client.ReadKeptRoleCursor(testwait.Context(t), r.role)
	if err != nil {
		t.Fatalf("read role %s's drain cursor: %v", r.role, err)
	}
	return stored.Cursor
}

// requireGuardLetGoWhileDown takes role's guard from guards, waiting lockLetGoBound for whatever
// holds it to let it go, as TestARoleKeepGuardIsReleasedBeforeWaitingForReconnect waits, and gives
// it back. It fails the test where the guard is still held at that bound, where what holds it
// returned first, on returned, or where client's connection reads up again while the hold still
// refuses every reconnect, so a guard the row took is one let go while the connection was down.
func requireGuardLetGoWhileDown[T any](t *testing.T, guards *roleKeepGuards, client *bus.Client, role string, returned <-chan T) {
	t.Helper()
	takeGuardLetGoWhileDown(t, guards, client, role, returned)()
}

// takeGuardLetGoWhileDown is requireGuardLetGoWhileDown for a row that goes on holding the guard:
// it returns the release of the guard it took.
func takeGuardLetGoWhileDown[T any](t *testing.T, guards *roleKeepGuards, client *bus.Client, role string, returned <-chan T) func() {
	t.Helper()
	guardCtx, cancel := context.WithTimeout(testwait.Context(t), lockLetGoBound)
	release, taken := guards.hold(guardCtx, role)
	cancel()
	if !taken {
		t.Fatalf("role %s's guard was not let go within %s while the connection was down: the call under it waits for the connection with the guard held", role, lockLetGoBound)
	}
	select {
	case got := <-returned:
		release()
		t.Fatalf("what held role %s's guard returned (%v) while the connection was down, before another caller gave the guard back: it gave up rather than wait with the guard let go", role, got)
	default:
	}
	if client.Connection().IsConnected() {
		release()
		t.Fatal("the main connection read up again while the hold still refused every reconnect, so the row cannot tell a guard let go from a connection back")
	}
	return release
}

// awaitForwardAwaitingItsAcknowledgement waits until the hold has withheld the stream's
// acknowledgement of the walk's forward and forwarded the PONG of that forward's flush, which
// bus.Client.StartRequestStoredWithin sends behind the publish: the forward then waits for its
// acknowledgement alone, which a cut ends. The acknowledgement can be withheld before the forward
// sends its flush, and a flush sent once the cut has begun the reconnect waits for the connection
// with the role's guard held, on a window the rig's fake clock never ends.
func awaitForwardAwaitingItsAcknowledgement(t *testing.T, held *testnats.HeldReplies) {
	t.Helper()
	testwait.Receive(t, "the hold to withhold the acknowledgement of the walk's forward", held.Withheld())
	testwait.Receive(t, "the hold to forward the PONG of the walk's forward's flush", held.Flushed())
}
