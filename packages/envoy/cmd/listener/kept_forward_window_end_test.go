package main

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A walk whose forward of a kept copy went out and whose window then ended with nothing answering
// it gives its claim of the copy up naming the copy as one whose forward may have reached the
// holder (bus.KeptRoleCursor.ForwardUnconfirmed), since that forward wraps bus.ErrUnacknowledged
// (mayHaveStored); the pass after the pause a failed walk earns (roleKeepDrainRetryPause) forwards
// the copy again under the same id, and the stream keeps one copy.
//
//   - flush: the hold withholds the PONG of the forward's flush, so its start
//     (bus.Client.StartRequestStoredWithin) waits on the flush when the window ends.
//   - acknowledgement: the hold withholds the stream's acknowledgement once the forward's flush has
//     come back, so its wait (bus.PendingForward.Wait) ends at the window with
//     bus.ErrForwardNotStored.
//
// The forward's window runs on the rig's fake clock (startRoleForward), which the row moves to the
// window's end once the forward waits, with the connection up. The flush row's hold kept a PONG
// from the client, which leaves nats.go's count of the flushes it waits on one behind the server's
// PONGs for as long as that connection lasts, so every later flush on it would wait for the next
// PONG: once the walk has ended, that row drops the connection and lets the client reconnect.
//
// The controls are bus.Client's startStoredForward wrapping only a loss of the connection after the
// send, and bus.PendingForward.Wait answering its deadline without bus.ErrUnacknowledged: each
// leaves the release naming no forward unconfirmed, and its row fails at its read of the cursor.
func TestAKeptForwardWhoseWindowEndsAfterItWentOutIsReleasedAsMaybeForwarded(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		// hold holds the forward's reply on subject and returns the wait for the forward to wait on it.
		hold     func(t *testing.T, hold *testnats.ReplyHold, subject string) func()
		keptPong bool
	}{
		{"flush", func(t *testing.T, hold *testnats.ReplyHold, subject string) func() {
			flush := hold.HoldFlush(subject)
			return func() {
				testwait.Receive(t, "the hold to withhold the PONG of the flush of the walk's forward", flush.Withheld())
			}
		}, true},
		{"acknowledgement", func(t *testing.T, hold *testnats.ReplyHold, subject string) func() {
			held := hold.Hold(subject)
			return func() { awaitForwardAwaitingItsAcknowledgement(t, held) }
		}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newUnsentWriteRig(t, "window-end-"+row.name, func(client *bus.Client, clk *clocktest.Fake) roleForwardStart {
				return startRoleForward(client, clk)
			})
			subject := contracts.LegacyAgentSubject(rig.holder)
			awaitForwardWaiting := row.hold(t, rig.hold, subject)
			ended := startDrain(testwait.Context(t), rig.cfg, rig.role, time.Now)
			awaitForwardWaiting()
			rig.endForwardWindow(t)
			awaitHandoverPause(t, rig.clk, roleKeepDrainRetryPause)
			if row.keptPong {
				dropped := rig.client.Connection()
				reconnects := dropped.Stats().Reconnects
				rig.hold.Drop()
				testwait.Until(t, "the main connection to reconnect once the hold dropped it (the last read is its status)", func() (string, bool) {
					conn := rig.client.Connection()
					back := (conn != dropped || conn.Stats().Reconnects > reconnects) && conn.IsConnected()
					return conn.Status().String(), back
				})
			} else {
				rig.hold.Release()
			}

			released := rig.cursor(t)
			if released.Claiming != 0 || released.Kept >= rig.kept.sequence {
				t.Fatalf("role %s's cursor once the forward's window ended is %+v; want the walk's claim of the copy at %d given up for the next walk",
					rig.role, released, rig.kept.sequence)
			}
			if released.ForwardUnconfirmed != rig.kept.sequence {
				t.Fatalf("role %s's cursor once the forward's window ended is %+v; want the release to name the copy at %d as one whose forward may have reached the holder: the forward went out",
					rig.role, released, rig.kept.sequence)
			}
			if forwarded := rig.forwardsMade(); forwarded != 1 {
				t.Fatalf("the walks made %d forwards before the handover's pause ended; want the one whose window ended", forwarded)
			}
			rig.clk.Advance(roleKeepDrainRetryPause)
			if err := testwait.Receive(t, "the handover to end once its next walk forwarded the copy again", ended); err != nil {
				t.Fatalf("the handover whose next walk forwarded the copy again reported %v; want nothing:\n%s", err, rig.harness.logs.String())
			}
			if forwarded := rig.forwardsMade(); forwarded != 2 {
				t.Fatalf("the walks made %d forwards; want the one whose window ended and the one after the pause", forwarded)
			}
			if cursor := rig.cursor(t); cursor != (bus.KeptRoleCursor{Kept: rig.kept.sequence}) {
				t.Fatalf("role %s's cursor after the handover is %+v; want it kept at the copy at %d with nothing claimed", rig.role, cursor, rig.kept.sequence)
			}
			if got := storedForwards(t, rig.client, subject); got != 1 {
				t.Fatalf("the stream holds %d copies on %s; want 1: both forwards carry one Nats-Msg-Id", got, subject)
			}
		})
	}
}

// endForwardWindow moves the rig's clock to the end of the window of the walk's forward, which
// startRoleForward arms on that clock before the publish, roleForwardBound from the clock's start.
func (r *unsentWriteRig) endForwardWindow(t *testing.T) {
	t.Helper()
	r.clk.AwaitArmedAt(t, "the window of the walk's forward", r.clk.Now().Add(roleForwardBound()))
	r.clk.Advance(roleForwardBound())
}
