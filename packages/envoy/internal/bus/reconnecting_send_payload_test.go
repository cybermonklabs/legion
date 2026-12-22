package bus

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	resendPastLimitMsgID = "resend-past-limit-id"
	// The two servers' max payloads, and the size, headers included, of each message a cell sends,
	// between them.
	resendSmallLimit = 16 << 10
	resendSize       = 32 << 10
	resendLargeLimit = 64 << 10
)

// A stored send whose first send's acknowledgement a drop lost, and whose send again on the server
// the client reconnects to is refused for size there, answers ErrTooLarge wrapped in
// ErrUnacknowledged (sendStored): the first send may be stored on the server it reached before the
// drop, and a bare ErrTooLarge would tell the caller that nothing was stored. Each message, its
// headers included, fits A's max payload and is past B's.
//
// The client reaches A through a reply hold (testnats.ReplyHold), while B runs behind a gate
// (testnats.Gate) that stays closed until the cell needs the client there, so each dial of B is
// refused at once until then. The hold withholds the acknowledgement of the send's first send,
// which A stores; the gate then opens and the hold cuts A off, so the client reconnects to B, where
// sendStored sends again under the same Nats-Msg-Id and nats.go refuses the message for size. The
// publish's bound stands still (WithPublishAcknowledgementClock). The raw stored write is
// PublishRetained's, under a Nats-Msg-Id and no precondition: a cursor write (PublishCursorAt) is
// never sent again.
func TestAStoredResendRefusedForSizeAfterAReconnectSaysTheFirstSendMayHaveStoredIt(t *testing.T) {
	t.Parallel()
	for _, path := range []struct {
		name, subject, what string
		send                func(ctx context.Context, c *Client, subject string, item contracts.Envelope, data []byte) error
	}{
		{
			name:    "stored-envelope",
			subject: contracts.AgentSubject(contracts.NoProject, "ses_resend_past_limit_envelope"),
			what:    "a stored envelope publish (PublishStoredAck)",
			send: func(ctx context.Context, c *Client, subject string, item contracts.Envelope, _ []byte) error {
				_, err := c.PublishStoredAck(ctx, subject, item, resendPastLimitMsgID)
				return err
			},
		},
		{
			name:    "raw-write",
			subject: contracts.AgentSubject(contracts.NoProject, "ses_resend_past_limit_raw"),
			what:    "a raw stored write (PublishRetained)",
			send: func(ctx context.Context, c *Client, subject string, _ contracts.Envelope, data []byte) error {
				_, err := c.PublishRetained(ctx, subject, data, resendPastLimitMsgID)
				return err
			},
		},
	} {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			a, aURL := testnats.StartConfig(t, fmt.Sprintf("max_payload: %d\n", resendLargeLimit), []string{"-js"}, true)
			b, gate := streamServerBehindAClosedGate(t, resendSmallLimit)
			hold := testnats.StartReplyHold(t, aURL)
			client, err := ConnectOwningStream([]string{hold.URL(), gate.URL()}, answered(t, WithReplicas(1),
				WithPublishAcknowledgementClock(clocktest.Held()), WithReconnectWait(shortReconnectWait))...)
			if err != nil {
				t.Fatalf("connect with A, through the reply hold, and B in the pool: %v", err)
			}
			t.Cleanup(func() { closeClient(t, client) })
			conn := client.Connection()
			if limit := conn.MaxPayload(); limit != resendLargeLimit {
				t.Fatalf("the client connected to %s, whose max payload is %d, want A, whose max payload is %d", conn.ConnectedUrl(), limit, resendLargeLimit)
			}
			// The message's Nats-Msg-Id header counts against the limit with its data.
			const header = "NATS/1.0\r\nNats-Msg-Id: " + resendPastLimitMsgID + "\r\n\r\n"
			item := contracts.Envelope{EventID: "resend-past-limit", SourceEventID: resendPastLimitMsgID, Topic: path.subject, IssuedAt: 1}
			data := sizeEnvelopeJSON(t, &item, resendSize-len(header))

			held := hold.Hold(path.subject)
			answers := make(chan error, 1)
			go func() {
				// A send that fails from ctx's end at the give-up answers nothing, so the wait on
				// answers names its give-up rather than a failure the give-up caused.
				if err := path.send(ctx, client, path.subject, item, data); err == nil || !testwait.PastGiveUp(ctx) {
					answers <- err
				}
			}()
			testwait.Receive(t, "the hold to withhold the acknowledgement of the "+path.name+" send's first send", held.Withheld())
			gate.Open()
			hold.Cut()
			err = testwait.Receive(t, "the "+path.name+" send to answer once it was sent again on B", answers)
			if !errors.Is(err, ErrUnacknowledged) || !errors.Is(err, ErrTooLarge) {
				t.Fatalf("%s whose acknowledgement the drop lost, sent again and refused for size on the server it reconnected to, answered %v; want ErrTooLarge wrapped in ErrUnacknowledged, since its first send may have stored it on the server before the reconnect", path.what, err)
			}
			if stored := a.StoredOn(t, ctx, Stream, path.subject); stored != 1 {
				t.Fatalf("A's stream holds %d messages on %s, want the one the %s send's first send stored", stored, path.subject, path.name)
			}
			if stored := b.StoredOn(t, ctx, Stream, path.subject); stored != 0 {
				t.Fatalf("B's stream holds %d messages on %s, want none: its max payload of %d is below the %d-byte message", stored, path.subject, resendSmallLimit, resendSize)
			}
		})
	}
}

// streamServerBehindAClosedGate starts a server whose max payload is maxPayload, makes the
// notification stream there, and returns the server with a gate to it (testnats.Gate) that is
// closed, so a client that names the gate in its pool reaches the server only once the test opens
// it.
func streamServerBehindAClosedGate(t *testing.T, maxPayload int) (*testnats.Server, *testnats.Gate) {
	t.Helper()
	server, uri := testnats.StartConfig(t, fmt.Sprintf("max_payload: %d\n", maxPayload), []string{"-js"}, true)
	gate := testnats.StartGate(t, server)
	owner, err := ConnectOwningStream([]string{uri}, answered(t, WithReplicas(1))...)
	if err != nil {
		t.Fatalf("connect to the server whose max payload is %d to make the stream there: %v", maxPayload, err)
	}
	closeClient(t, owner)
	gate.Close()
	return server, gate
}
