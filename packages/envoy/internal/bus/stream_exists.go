package bus

import (
	"context"
	"errors"
	"fmt"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// streamReadStep names the steps of StreamExists and AwaitConnected before which each takes a
// lock that a reconnect's handshake can hold (streamReadStepForTest).
type streamReadStep uint8

const (
	beforeStreamJS streamReadStep = iota
	beforeConnectionChanged
	beforeConnected
)

// StreamExists reads the notification stream's info once. A stream with no leader still exists.
// Only a not-found answer means absence; a denied read, a lost connection or a server without
// JetStream leaves presence unknown and returns an error.
//
// Both JS and the request can wait for locks, so they run off the caller's goroutine. If ctx ends
// before the caller takes the answer, the caller returns its error without waiting for the locks.
func (c *Client) StreamExists(ctx context.Context) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	answer := make(chan error, 1)
	go func() {
		streamReadStepForTest(c, beforeStreamJS)
		js := c.JS()
		if err := ctx.Err(); err != nil {
			answer <- err
			return
		}
		// The client's context reads its own publish refusals (readsOwnRefusals).
		_, err := js.StreamInfo(Stream, nats.Context(ctx))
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
			streamReadStepForTest(c, beforeConnectionChanged)
			changed := c.ConnectionChanged()
			if ctx.Err() != nil {
				return
			}
			streamReadStepForTest(c, beforeConnected)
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
