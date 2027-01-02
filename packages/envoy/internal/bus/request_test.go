package bus

import (
	"context"
	"fmt"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestALostConnectionEndsOnlyTheRequestsItCutOff(t *testing.T) {
	t.Parallel()
	client, hold := heldClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), ownWait(t))
	defer cancel()
	answered, err := RequestOnConnection(ctx, client, func(ctx context.Context) (string, error) { return "answer", nil })
	if err != nil || answered != "answer" {
		t.Fatalf("a request that answered returned %q, %v", answered, err)
	}
	conn := client.Connection()
	life, before := lifeOf(conn).current(), conn.Stats().Reconnects
	hold.Drop()
	testwait.Receive(t, "the life before the hold's drop to end at nats.go's report of the drop", life)
	waitForReconnect(t, conn, before)
	if _, err := RequestOnConnection(ctx, client, func(ctx context.Context) (*nats.StreamInfo, error) {
		return client.js.StreamInfo(Stream, nats.Context(ctx))
	}); err != nil {
		t.Fatalf("a request on the reconnected connection answered %v", err)
	}
}

func waitForReconnect(t *testing.T, conn *nats.Conn, before uint64) {
	t.Helper()
	testwait.Until(t, "control: nats.go to reconnect after the cut, with the reconnect counted", func() (string, bool) {
		status, reconnects := conn.Status(), conn.Stats().Reconnects
		return fmt.Sprintf("status %v, %d reconnect(s)", status, reconnects-before), status == nats.CONNECTED && reconnects != before
	})
}

func (c *Client) requestCore(ctx context.Context, subject, reply string, header nats.Header) (*nats.Msg, error) {
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, storedMessageWait)
		defer cancel()
	}
	for {
		watch, err := c.watchForSend(ctx)
		if err != nil {
			return nil, err
		}
		answer, err := c.requestCoreOn(ctx, watch, &nats.Msg{Subject: subject, Reply: reply, Header: header},
			func(requestCtx context.Context, request *nats.Msg) error {
				return c.publishConfirmedOn(ctx, requestCtx, watch, request)
			})
		if !sentNothingWhileDown(ctx, err) {
			return answer, err
		}
	}
}
