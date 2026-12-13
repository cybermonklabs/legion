package bus

import (
	"context"
	"errors"
	"fmt"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// StreamExists reads the notification stream's info once. A stream with no leader still exists.
// Only a not-found answer means absence; a denied read, a lost connection or a server without
// JetStream leaves presence unknown and returns an error.
//
// Both the native handle lookup and the request can wait for locks, so they run off the caller's
// goroutine. If ctx ends before the caller takes the answer, it returns without waiting for locks.
func (c *Client) StreamExists(ctx context.Context) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	answer := make(chan error, 1)
	go func() {
		if hook := streamReadStepHook.Load(); hook != nil {
			(*hook)(c, beforeStreamJS)
		}
		conn, js := c.jetStreamHandle()
		if err := ctx.Err(); err != nil {
			answer <- err
			return
		}
		_, err := refusedBy(c, []string{streamInfoSubject}, func() (jetstream.Stream, error) {
			stream, _, err := Bounded(ctx, nil, func() (jetstream.Stream, error) { return js.Stream(ctx, Stream) })
			return stream, namedOn(ctx, conn, legacyPublishAnswer(err, nats.ErrNoResponders))
		})
		answer <- err
	}()
	select {
	case <-ctx.Done():
		return false, ctx.Err()
	case err := <-answer:
		if ended := ctx.Err(); ended != nil {
			return false, ended
		}
		switch {
		case err == nil:
			return true, nil
		case errors.Is(err, ErrReconnecting):
			return false, err
		case errors.Is(err, nats.ErrStreamNotFound), errors.Is(err, jetstream.ErrStreamNotFound):
			return false, nil
		case errors.Is(err, nats.ErrNoResponders):
			// A server with JetStream off has no responder on the stream info subject.
			return false, fmt.Errorf("%w: %w", nats.ErrJetStreamNotEnabled, err)
		default:
			return false, err
		}
	}
}

// AwaitConnected reports whether c becomes connected before ctx ends. It takes the change signal
// before each status read, so a connection made between the read and the wait still wakes it.
// Both reads can wait for a lock held through a reconnect's handshake, so the caller waits only
// for the answer or for ctx, with no minimum wait after ctx ends.
func (c *Client) AwaitConnected(ctx context.Context) bool {
	if ctx.Err() != nil {
		return false
	}
	connected := make(chan struct{}, 1)
	go func() {
		for ctx.Err() == nil {
			if hook := streamReadStepHook.Load(); hook != nil {
				(*hook)(c, beforeConnectionChanged)
			}
			changed := c.ConnectionChanged()
			if ctx.Err() != nil {
				return
			}
			if hook := streamReadStepHook.Load(); hook != nil {
				(*hook)(c, beforeConnected)
			}
			if c.Connected() {
				connected <- struct{}{}
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-changed:
			}
		}
	}()
	select {
	case <-ctx.Done():
		return false
	case <-connected:
		return ctx.Err() == nil
	}
}
