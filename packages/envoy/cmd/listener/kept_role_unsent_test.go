// What a kept-lane handover does with a call it makes under the role's guard while the listener's
// main connection is down: the call sends nothing and answers the loss at once (bus.WithLockHeld),
// the handover lets the guard go while it waits for the connection, and once the connection is
// back it takes the guard again and makes the call again, a cursor write included.

package main

import (
	"context"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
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
// connection back. Every wait is bounded by the test's deadline alone, and the discovery's window
// runs on a fake clock nothing moves.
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
	guard := &keptRoleGuard{take: func(ctx context.Context) (func(), bool) { return guards.hold(ctx, role) }}
	if !guard.retake(ctx) {
		t.Fatalf("take role %s's guard for the discovery", role)
	}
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

// A walk whose forward of a kept copy lost its answer with the main connection gives its claim of
// the copy up (roleKeepLaneCursor.release) under the role's guard while that connection is down, so
// the bus refuses the release unsent rather than wait for the connection with the guard held. The
// handover keeps the release (unsentCursorWrite), lets the guard go, waits for the connection,
// takes the guard again and sends the release again: the cursor claims nothing once the connection
// is back, and the pass after the first pause a failed walk earns (roleKeepDrainRetryPause) forwards
// the copy again, where the walk's own claim would otherwise hold the lane for
// bus.KeptRoleClaimWindow.
//
// The forward goes through the listener's main client (startRoleForward). The hold withholds its
// acknowledgement, then cuts the connection and refuses every reconnect, so the forward answers
// bus.ErrRequestLostWithConnection and the release after it finds the connection down. The row
// waits until the handover lets the guard go, which it does only once the walk has returned, lets
// the connection back, and reads the cursor while the handover waits in its pause on a fake clock
// nothing else moves; then it moves that clock past the pause and requires the copy forwarded a
// second time and the cursor past it.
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
	testwait.Receive(t, "the hold to withhold the acknowledgement of the walk's forward", held.Withheld())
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
// (unsentCursorWrite), lets the guard go, waits for the connection, takes the guard again and sends
// the confirm again: once the connection is back the cursor stands at the copy with nothing
// claimed, the copy is reported once as forwarded, and the handover ends with nothing to report
// and no second forward, where the walk's own claim would otherwise hold the lane for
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
	var attempts atomic.Int32
	rig := newUnsentWriteRig(t, "unsent-confirm", func(*bus.Client, *clocktest.Fake) roleForwardStart {
		return inlineForward(func(string, contracts.Envelope, string, time.Duration) error {
			return paused.forward(int(attempts.Add(1)))
		})
	})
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

// newUnsentWriteRig builds the rig for role, whose forwards go through what forward builds on the
// rig's client and clock.
func newUnsentWriteRig(t *testing.T, role string, forward func(*bus.Client, *clocktest.Fake) roleForwardStart) *unsentWriteRig {
	t.Helper()
	hold := testnats.StartReplyHold(t, testnats.URL(t))
	client := setupPublishTestClientOn(t, hold.URL())
	harness, _ := heldSessionHarness(t, client)
	rig := &unsentWriteRig{hold: hold, client: client, harness: harness, clk: clocktest.New(time.Now()), role: role, holder: "ses_" + role}
	kept, err := keepRoleMessage(harness.config, role, listenerTestEnvelope(contracts.RoleTopicPrefix+role, role+"-1"), bus.Keep{})
	if err != nil {
		t.Fatalf("keep the copy; the listener log says why:\n%s", harness.logs.String())
	}
	rig.kept = kept
	claimRoleWith(t, harness, rig.holder, role, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true})
	rig.cfg = harness.config
	rig.cfg.clock = rig.clk
	start := forward(client, rig.clk)
	rig.cfg.forwardRole = func(subject string, item contracts.Envelope, msgID string, timeout time.Duration, keep bus.Keep) (func() (bus.StoredAck, error), error) {
		rig.forwards.Add(1)
		return start(subject, item, msgID, timeout, keep)
	}
	return rig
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

// requireGuardLetGoWhileDown takes role's guard from guards, waiting with the test's deadline alone
// for whatever holds it to let it go, and gives it back. It fails the test where what holds it
// returned first, on returned, or where client's connection reads up again while the hold still
// refuses every reconnect, so a guard the row took is one let go while the connection was down.
func requireGuardLetGoWhileDown[T any](t *testing.T, guards *roleKeepGuards, client *bus.Client, role string, returned <-chan T) {
	t.Helper()
	release, taken := guards.hold(testwait.Context(t), role)
	if !taken {
		t.Fatalf("role %s's guard was not let go while the connection was down: the call under it waits for the connection with the guard held", role)
	}
	defer release()
	select {
	case got := <-returned:
		t.Fatalf("what held role %s's guard returned (%v) while the connection was down, before another caller gave the guard back: it gave up rather than wait with the guard let go", role, got)
	default:
	}
	if client.Connection().IsConnected() {
		t.Fatal("the main connection read up again while the hold still refused every reconnect, so the row cannot tell a guard let go from a connection back")
	}
}
