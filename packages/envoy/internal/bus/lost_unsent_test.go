package bus

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A stored publish made under a lock (WithLockHeld) whose connection drops between the publish's
// wait for its connection (publishStoredEnvelope) and its send is not sent: the send's own wait
// reads the connection down and answers the loss, unsent (connForRequest, RequestUnsent), before
// the send is handed to nats.go. The publish answers ErrRequestLostWithConnection without
// ErrUnacknowledged, since the stream cannot hold what was never sent, so a caller that counts what
// it stored (cmd/listener's sender limit) counts nothing for it. Two rules of sendStored each keep
// it so: a send never handed to nats.go is not live, and sendUnanswered does not count a loss
// marked unsent. The row's seam (withBeforeStoredSend) runs once the publish's wait has read the
// connection connected and its send is due: it cuts the connection, refusing every reconnect
// (testnats.ReplyHold.Cut), and returns once nats.go reads the connection down.
//
// The control is both rules taken out: sendStored reading a send it never handed to nats.go as
// live, and sendUnanswered counting a loss marked unsent; the publish's error wraps
// ErrUnacknowledged. Either rule left in passes the row.
func TestAStoredPublishItsLostConnectionKeptFromBeingSentIsNoErrUnacknowledged(t *testing.T) {
	t.Parallel()
	hold := testnats.StartReplyHold(t, testnats.URL(t))
	var armed atomic.Bool
	var client *Client
	client, err := ConnectOwningStream([]string{hold.URL()}, WithReplicas(1), withBeforeStoredSend(func(resend bool) {
		if resend || !armed.CompareAndSwap(true, false) {
			return
		}
		hold.Cut()
		testwait.Eventually(t, "nats.go to read the cut connection down", func() bool { return !natsReadsConnected(client) })
	}))
	if err != nil {
		t.Fatalf("connect through the hold: %v", err)
	}
	t.Cleanup(client.Close)
	t.Cleanup(hold.Restore)
	ctx, cancel := context.WithTimeout(WithLockHeld(context.Background()), ownWait(t))
	defer cancel()
	subject := contracts.AgentSubject(contracts.NoProject, "ses_lost_unsent")
	armed.Store(true)
	_, err = client.PublishStoredAck(ctx, subject, contracts.Envelope{Topic: subject, Source: "test", DedupeKey: "lost-unsent"}, "lost-unsent")
	if armed.Load() {
		t.Fatalf("the publish answered %v before its send was due, so the row shows nothing", err)
	}
	if !errors.Is(err, ErrRequestLostWithConnection) || !RequestUnsent(err) || errors.Is(err, ErrUnacknowledged) {
		t.Fatalf("a publish under a lock whose connection dropped before its send answered %v (unsent: %t), want ErrRequestLostWithConnection, unsent, and no ErrUnacknowledged: it was never sent", err, RequestUnsent(err))
	}
	if ctx.Err() != nil {
		t.Fatalf("the publish answered only once its own deadline ended (%v), want the loss at once", ctx.Err())
	}
}
