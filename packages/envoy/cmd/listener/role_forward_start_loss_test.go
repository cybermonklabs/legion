package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A role forward whose start the drop of its connection lost (bus.Client.StartRequestStoredWithin,
// through startRoleForward) is made again by the caller that answers for it, under the same
// Nats-Msg-Id, and the stream keeps one copy of it on the holder's agent subject. The hold withholds
// the PONG of the forward's flush and the stream's acknowledgement, so the forward reaches the
// stream while its start still waits on the flush; it then cuts the connection and refuses every
// reconnect, so the start answers bus.ErrRequestLostWithConnection, after its publish went out,
// while the connection is down. Each row lets the connection back only once that start has ended.
//
//   - sendToRole: the publish route's send holds nothing across its forward. Its next pass
//     forwards again once the connection is back, the stream answers that forward a duplicate of
//     the copy the lost one stored, and the send answers 200.
//   - walkKeptRole: a kept lane's walk forwards under the role's guard, with the guard's mark, so
//     its forward meets the connection down without waiting for it. The walk ends with the loss
//     and gives its claim of the copy up, naming the copy as one whose forward may have reached
//     the holder (bus.KeptRoleCursor.ForwardUnconfirmed), since the lost start's publish went out
//     (bus.ErrUnacknowledged); its handover lets the guard go while it waits for the connection,
//     which the row takes, sends that release again once the connection is back, and after the
//     pause a failed walk earns (roleKeepDrainRetryPause) walks the lane again: the copy is
//     forwarded under the same id and the cursor moves past it.
//
// The send's forward window, the routes' bounds and the handover's pauses run on clocks nothing but
// the row moves, so what ends a forward is the bus, and what sends it again is its caller.
//
// The controls are sendToRole's loop ended after its first pass, which answers the 503 maybe_stored
// of a forward the stream may hold (roleSend.windowEnded), since the lost start's publish went out;
// walkKeptRole returning its forward's failure without the release, which
// leaves the cursor claiming the copy once the connection is back; keptRoleGuard.awaitReconnect
// waiting for the connection before it lets the guard go, which keeps the guard through the outage
// on a window the rig's clock never ends, so the row fails at its take of the guard, at the test's
// give-up; and bus.Client's startStoredForward answering its loss after the send without
// bus.ErrUnacknowledged, which leaves the release naming no forward unconfirmed.
func TestARoleForwardWhoseStartLostItsConnectionIsSentAgainByItsCaller(t *testing.T) {
	t.Parallel()

	t.Run("sendToRole", func(t *testing.T) {
		t.Parallel()
		hold := testnats.StartReplyHold(t, testnats.URL(t))
		client := setupPublishTestClientOn(t, hold.URL(), bus.WithReconnectWait(10*time.Millisecond))
		harness := newListenerDeliveryHarness(t)
		const holder = "ses_forward_start_lost_holder"
		role := "forward-start-lost-" + id.New()[:8]
		claimRoleFor(t, harness.registry, harness.sessions, holder, role, nil)
		subject := contracts.LegacyAgentSubject(holder)

		d := harness.publishDeps(t)
		starts := newRecordedForwardStarts(startRoleForward(client, newHeldBounds()))
		d.delivery.forwardRole = starts.forward

		flush := hold.HoldFlush(subject)
		hold.Hold(subject)
		body := messageJSON(t, map[string]any{"topic": contracts.RoleTopicPrefix + role, "source": "agent", "source_session": "ses_forward_start_lost_sender",
			"message": "a role message whose forward's start the drop lost", "idempotency_key": id.New()}, nil)
		request := httptest.NewRequest(http.MethodPost, "/v1/messages/publish", strings.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		answers := serveInBackground(publishHandler(d, logging.NewWithWriter("test", &cmdtest.LockedBuffer{})), request)
		testwait.Until(t, "the hold to withhold the PONG of the flush of the send's forward", func() (struct{}, bool) {
			select {
			case recorder := <-answers:
				t.Fatalf("the role send answered %d %s before the hold withheld its forward's flush", recorder.Code, recorder.Body.String())
			case <-flush.Withheld():
				return struct{}{}, true
			default:
			}
			return struct{}{}, false
		})
		cutMainConnection(t, hold, client)
		lost := testwait.Receive(t, "the start of the send's first forward to end", starts.first)
		hold.Restore()
		requireStartLostAfterItsPublish(t, lost)

		recorder := testwait.Receive(t, "the role send's answer once its connection is back", answers)
		if recorder.Code != http.StatusOK {
			t.Fatalf("the role send whose forward's start the drop lost answered %d %s; want the 200 of the copy the lost forward stored, named by the forward sent again",
				recorder.Code, strings.TrimSpace(recorder.Body.String()))
		}
		starts.requireSentAgainUnderOneID(t)
		if got := storedForwards(t, harness.client, subject); got != 1 {
			t.Fatalf("the stream holds %d copies on %s; want 1: both forwards carry one Nats-Msg-Id", got, subject)
		}
	})

	t.Run("walkKeptRole", func(t *testing.T) {
		t.Parallel()
		var starts *recordedForwardStarts
		rig := newUnsentWriteRig(t, "forward-start-lost", func(client *bus.Client, clk *clocktest.Fake) roleForwardStart {
			starts = newRecordedForwardStarts(startRoleForward(client, clk))
			return starts.forward
		})
		subject := contracts.LegacyAgentSubject(rig.holder)
		flush := rig.hold.HoldFlush(subject)
		rig.hold.Hold(subject)
		ended := startDrain(testwait.Context(t), rig.cfg, rig.role, time.Now)
		testwait.Receive(t, "the hold to withhold the PONG of the flush of the walk's forward", flush.Withheld())
		cutMainConnection(t, rig.hold, rig.client)
		lost := testwait.Receive(t, "the start of the walk's forward to end", starts.first)
		requireGuardLetGoWhileDown(t, rig.cfg.roleKeepDrains, rig.client, rig.role, ended)
		rig.hold.Restore()
		requireStartLostAfterItsPublish(t, lost)

		awaitHandoverPause(t, rig.clk, roleKeepDrainRetryPause)
		released := rig.cursor(t)
		if released.Claiming != 0 || released.Kept >= rig.kept.sequence {
			t.Fatalf("role %s's cursor once the connection was back is %+v; want the walk's claim of the copy at %d given up for the next walk",
				rig.role, released, rig.kept.sequence)
		}
		if released.ForwardUnconfirmed != rig.kept.sequence {
			t.Fatalf("role %s's cursor once the connection was back is %+v; want the release to name the copy at %d as one whose forward may have reached the holder: the lost start's publish went out",
				rig.role, released, rig.kept.sequence)
		}
		if forwarded := rig.forwardsMade(); forwarded != 1 {
			t.Fatalf("the walks made %d forwards before the handover's pause ended; want the one whose start was lost", forwarded)
		}
		rig.clk.Advance(roleKeepDrainRetryPause)
		if err := testwait.Receive(t, "the handover to end once its next walk forwarded the copy again", ended); err != nil {
			t.Fatalf("the handover whose next walk forwarded the copy again reported %v; want nothing:\n%s", err, rig.harness.logs.String())
		}
		starts.requireSentAgainUnderOneID(t)
		if cursor := rig.cursor(t); cursor != (bus.KeptRoleCursor{Kept: rig.kept.sequence}) {
			t.Fatalf("role %s's cursor after the handover is %+v; want it kept at the copy at %d with nothing claimed", rig.role, cursor, rig.kept.sequence)
		}
		if got := storedForwards(t, rig.client, subject); got != 1 {
			t.Fatalf("the stream holds %d copies on %s; want 1: both forwards carry one Nats-Msg-Id", got, subject)
		}
	})
}

// recordedForwardStarts is a role forward's start that records the Nats-Msg-Id of each forward made
// through it, and hands the first forward's start error on first.
type recordedForwardStarts struct {
	start  roleForwardStart
	first  chan error
	mu     sync.Mutex
	msgIDs []string
}

func newRecordedForwardStarts(start roleForwardStart) *recordedForwardStarts {
	return &recordedForwardStarts{start: start, first: make(chan error, 1)}
}

func (r *recordedForwardStarts) forward(ctx context.Context, subject string, item contracts.Envelope, msgID string, timeout time.Duration, keep bus.Keep) (func() (bus.StoredAck, error), error) {
	r.mu.Lock()
	r.msgIDs = append(r.msgIDs, msgID)
	first := len(r.msgIDs) == 1
	r.mu.Unlock()
	wait, err := r.start(ctx, subject, item, msgID, timeout, keep)
	if first {
		r.first <- err
	}
	return wait, err
}

// requireSentAgainUnderOneID fails the test unless two forwards were made, the lost one and the one
// its caller made again, under one Nats-Msg-Id.
func (r *recordedForwardStarts) requireSentAgainUnderOneID(t *testing.T) {
	t.Helper()
	r.mu.Lock()
	msgIDs := slices.Clone(r.msgIDs)
	r.mu.Unlock()
	if len(msgIDs) != 2 || msgIDs[0] != msgIDs[1] {
		t.Fatalf("the forwards were made under the Nats-Msg-Ids %q; want the lost one and the one its caller made again, under one id", msgIDs)
	}
}

// requireStartLostAfterItsPublish fails the test unless err, a forward's start, is the loss of its
// connection after its publish went out, which the stream may hold: a start that returned no error
// left the loss to the forward's wait, and one that sent nothing stored nothing.
func requireStartLostAfterItsPublish(t *testing.T, err error) {
	t.Helper()
	if !errors.Is(err, bus.ErrRequestLostWithConnection) || bus.RequestUnsent(err) {
		t.Fatalf("the first forward's start ended %v while the connection was down; want bus.ErrRequestLostWithConnection after its publish went out", err)
	}
}
