//go:build testhooks

package bus

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
)

func TestAStoredWriteOnAReplacedConnectionsContextIsMadeOnTheReplacement(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, subject string
		write         func(ctx context.Context, c *Client, subject string) (StoredAck, error)
	}{
		{"a cursor write under an expected last sequence", KeptRoleCursorSubject("stale-handle-cursor"), func(ctx context.Context, c *Client, subject string) (StoredAck, error) {
			sequence, err := c.PublishCursorAt(ctx, subject, []byte(`{"kept":1}`), 0)
			return StoredAck{Sequence: sequence}, err
		}},
		{"a raw write with no message id", SessionResumeSubject("ses_stale_handle_no_id"), func(ctx context.Context, c *Client, subject string) (StoredAck, error) {
			return c.publishStoredRaw(ctx, subject, []byte(`{"floor":1}`), nil)
		}},
		{"a raw write under a message id, made under a held lock", SessionResumeSubject("ses_stale_handle_held"), func(ctx context.Context, c *Client, subject string) (StoredAck, error) {
			return c.publishStoredRaw(WithLockHeld(ctx), subject, []byte(`{"floor":1}`), msgIDHeader("stale-handle-held"))
		}},
		{"a publish under a message id whose caller reads the verdict", contracts.AgentSubject(contracts.NoProject, "ses_stale_handle_ack"), func(ctx context.Context, c *Client, subject string) (StoredAck, error) {
			return c.PublishStoredAck(ctx, subject, contracts.Envelope{Topic: subject, Source: "test", DedupeKey: "stale-handle-ack"}, "stale-handle-ack")
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var stage atomic.Pointer[func(resend bool)]
			client, err := ConnectOwningStream([]string{testnats.URL(t)}, withBeforeStoredSend(func(resend bool) {
				if run := stage.Load(); run != nil {
					(*run)(resend)
				}
			}))
			if err != nil {
				t.Fatalf("connect the client: %v", err)
			}
			t.Cleanup(client.Close)
			ctx, cancel := context.WithTimeout(context.Background(), ownWait(t))
			defer cancel()

			closed := client.Connection()
			var replaced *nats.Conn
			var replaceErr error
			ran := false
			run := func(bool) {
				stage.Store(nil)
				ran = true
				closed.Close()
				replaceErr = client.ensureConnWithContext(ctx)
				replaced = client.Connection()
			}
			stage.Store(&run)
			ack, err := row.write(ctx, client, row.subject)
			stage.Store(nil)
			if !ran {
				t.Fatalf("the write made no stored send (%+v, %v), so no connection was replaced under it", ack, err)
			}
			if replaceErr != nil || replaced == closed || !replaced.IsConnected() {
				t.Fatalf("the client did not replace its closed connection before the send: %v", replaceErr)
			}
			if err != nil {
				if errors.Is(err, ErrUnacknowledged) {
					t.Fatalf("the write answered %v: it read the closed connection's refusal as a send the stream may hold, and made none on the replacement", err)
				}
				t.Fatalf("the write answered %v, want it made on the replacement and stored", err)
			}
			if ack.Sequence == 0 || ack.Duplicate || ack.Resent {
				t.Fatalf("the write answered %+v, want a new copy at a sequence of its own: its send on the closed connection's context sent nothing, so no copy can be that send's", ack)
			}
			if stored := storedOn(t, row.subject); stored != 1 {
				t.Fatalf("the stream holds %d messages on %s, want the one the send on the replacement stored", stored, row.subject)
			}
		})
	}
}

func withBeforeStoredSend(before func(resend bool)) ConnectOption {
	return clientOption(func(o *connectOpts) { o.beforeStoredSend = before })
}
