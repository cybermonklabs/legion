package bus

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const (
	resendPastLimitMsgID = "resend-past-limit-id"
	resendSmallLimit     = 16 << 10
	resendSize           = 32 << 10
	resendLargeLimit     = 64 << 10
)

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
			const header = "NATS/1.0\r\nNats-Msg-Id: " + resendPastLimitMsgID + "\r\n\r\n"
			item := contracts.Envelope{EventID: "resend-past-limit", SourceEventID: resendPastLimitMsgID, Topic: path.subject, IssuedAt: 1}
			data := sizeEnvelopeJSON(t, &item, resendSize-len(header))

			held := hold.Hold(path.subject)
			answers := make(chan error, 1)
			go func() {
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
