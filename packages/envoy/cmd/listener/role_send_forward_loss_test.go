package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A role send whose forward's acknowledgement (PendingForward.Wait) the drop of its connection lost
// is answered by the send's own recovery (sendToRole): the forward answers
// bus.ErrRequestLostWithConnection while the connection is still down, which is no refusal, so the
// send resolves the holder again and forwards again under the same Nats-Msg-Id once the connection
// is back. The stream answers that forward a duplicate of the copy the lost forward stored, and the
// send is answered 200 with that copy, the stream holding one copy for the holder.
//
// The forwards go through a hold that withholds the first forward's acknowledgement once its
// publish's flush has come back, and then cuts the connection, refusing every reconnect until the
// forward has answered. The routes' bounds and each forward's window run on clocks nothing moves
// (holdRouteBounds, newHeldBounds), so no bound ends a forward: what answers the send is the bus and
// the send's recovery.
//
// The control is sendToRole with its next pass taken out after a forward that failed with no
// refusal: the lost forward went out unanswered (bus.ErrUnacknowledged), so the send is answered
// the 503 maybe_stored of a forward the stream may hold (roleSend.windowEnded), not the 200 of the
// copy it stored.
func TestARoleSendWhoseForwardLostItsAcknowledgementWithItsConnectionForwardsAgain(t *testing.T) {
	t.Parallel()
	hold := testnats.StartReplyHold(t, testnats.URL(t))
	t.Cleanup(hold.Restore)
	client := setupPublishTestClientOn(t, hold.URL(), bus.WithReconnectWait(10*time.Millisecond))
	harness := newListenerDeliveryHarness(t)
	const holder = "ses_role_forward_lost_holder"
	role := "forward-lost-" + id.New()[:8]
	claimRoleFor(t, harness.registry, harness.sessions, holder, role, nil)
	subject := contracts.LegacyAgentSubject(holder)

	d := harness.publishDeps(t)
	forward := startRoleForward(client, newHeldBounds())
	var forwards atomic.Int32
	firstEnded := make(chan error, 1)
	d.delivery.forwardRole = func(ctx context.Context, to string, item contracts.Envelope, msgID string, timeout time.Duration, keep bus.Keep) (func() (bus.StoredAck, error), error) {
		n := forwards.Add(1)
		wait, err := forward(ctx, to, item, msgID, timeout, keep)
		if n != 1 {
			return wait, err
		}
		if err != nil {
			firstEnded <- err
			return nil, err
		}
		return func() (bus.StoredAck, error) {
			ack, err := wait()
			firstEnded <- err
			return ack, err
		}, nil
	}

	held := hold.Hold(subject)
	body := messageJSON(t, map[string]any{"topic": contracts.RoleTopicPrefix + role, "source": "agent", "source_session": "ses_role_forward_lost_sender",
		"message": "a role message whose forward's acknowledgement the drop lost", "idempotency_key": id.New()}, nil)
	request := httptest.NewRequest(http.MethodPost, "/v1/messages/publish", strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	answers := serveInBackground(publishHandler(d, logging.NewWithWriter("test", &cmdtest.LockedBuffer{})), request)
	testwait.Until(t, "the hold to withhold the first forward's acknowledgement once its flush came back", func() (struct{}, bool) {
		select {
		case recorder := <-answers:
			t.Fatalf("the role send answered %d %s before the hold withheld its forward's acknowledgement", recorder.Code, recorder.Body.String())
		default:
		}
		select {
		case <-held.Withheld():
		default:
			return struct{}{}, false
		}
		select {
		case <-held.Flushed():
			return struct{}{}, true
		default:
			return struct{}{}, false
		}
	})
	hold.Cut()
	lost := testwait.Receive(t, "the first forward whose acknowledgement the drop lost to end", firstEnded)
	connected := client.Connection().Status() == natsgo.CONNECTED
	hold.Restore()
	if !errors.Is(lost, bus.ErrRequestLostWithConnection) {
		t.Fatalf("the first forward whose acknowledgement the drop lost ended %v; want bus.ErrRequestLostWithConnection", lost)
	}
	if connected {
		t.Fatal("the first forward ended only once its connection was back; want it ended while the connection was down")
	}
	recorder := testwait.Receive(t, "the role send's answer once its connection is back", answers)

	if recorder.Code != http.StatusOK {
		t.Fatalf("the role send whose forward lost its acknowledgement answered %d %s; want the 200 of the copy the lost forward stored, named by the forward sent again",
			recorder.Code, strings.TrimSpace(recorder.Body.String()))
	}
	if got := forwards.Load(); got != 2 {
		t.Fatalf("the role send made %d forwards; want the lost one and the one sent again", got)
	}
	info, err := harness.client.JS().StreamInfo(bus.Stream, &natsgo.StreamInfoRequest{SubjectsFilter: subject}, natsgo.Context(testnats.Context(t)))
	if err != nil {
		t.Fatalf("read the stream's copies on %s: %v", subject, err)
	}
	if got := info.State.Subjects[subject]; got != 1 {
		t.Fatalf("the stream holds %d copies on %s; want 1: both forwards carry one Nats-Msg-Id", got, subject)
	}
}
