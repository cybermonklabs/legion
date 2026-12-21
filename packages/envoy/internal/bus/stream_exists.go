package bus

import (
	"context"
	"errors"
	"fmt"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/siterecord"
)

// StreamExists reads the notification stream's info once. A stream with no leader still exists.
// Only a not-found answer means absence; a denied read, a lost connection or a server without
// JetStream leaves presence unknown and returns an error.
//
// Both JS and the request can wait for locks, so they run off the caller's goroutine. If ctx ends
// before the caller takes the answer, the caller returns its error without waiting for the locks.
//
// The read follows its own connection for the loss (streamReadWatch). Its listener is registered
// before the request goes out and takes nats.go's report of the drop itself, so no goroutine of the
// bus's, and no lock nats.go holds, is between the drop and the answer.
func (c *Client) StreamExists(ctx context.Context) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	answer := make(chan error, 1)
	caller := siterecord.Spawn()
	go func() {
		defer caller.Adopt()()
		if hook := streamReadStepHook.Load(); hook != nil {
			(*hook)(c, beforeStreamJS)
		}
		c.mu.Lock()
		conn, js := c.Conn, c.js
		c.mu.Unlock()
		if err := ctx.Err(); err != nil {
			answer <- err
			return
		}
		answer <- c.streamReadWatch(ctx, conn, js)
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

// streamReadWatch reads the stream's info through js, the JetStream context the client built on
// conn, both read together under the client's lock, and answers the loss of conn at nats.go's
// report of it. It runs on the read's own goroutine (StreamExists), never the caller's.
//
// The listener is registered before the request goes out, so a drop under the request is reported
// to it, and its registration takes nats.go's connection lock, which a reconnect's handshake and a
// write to a stalled socket hold. A ctx that ends while it waits for that lock answers ctx, and
// nothing is sent. The request is marked as watched already (alreadyWatched), so it takes no watch
// of its own beside its call, and this listener is the one thing that ends the wait at the drop;
// the request itself runs on until ctx ends.
//
// nats.go answers a request a forced reconnect or a close cut off (nats.ErrDisconnected,
// nats.ErrConnectionClosed) in the same hold of its connection lock in which it reports the event.
// Such an answer is the request's loss once the listener has the report, or once conn is closed
// already, as it is when a close came before the listener was registered; that is how the bounded
// wait of every other watched call names it (boundedBeside) while the client still owns the closed
// connection, and it lasts only on a stopped client (streamReadAnswer). An answer ready when the
// wait begins is read first; otherwise the wait takes whichever is ready first, at random when both
// are. Each arm answers through streamReadAnswer, so the answer is the same either way. The
// listener is removed on a goroutine of its own: the removal takes nats.go's connection lock too,
// and a read that answered waits for no lock.
func (c *Client) streamReadWatch(ctx context.Context, conn *nats.Conn, js nats.JetStreamContext) error {
	read := func(ctx context.Context) error {
		// The client's context reads its own publish refusals (readsOwnRefusals).
		_, err := js.StreamInfo(Stream, nats.Context(ctx))
		return err
	}
	reports := conn.StatusChanged(nats.RECONNECTING, nats.DISCONNECTED, nats.CLOSED)
	defer func() { go conn.RemoveStatusListener(reports) }()
	if err := ctx.Err(); err != nil {
		return err
	}
	answered := make(chan error, 1)
	caller := siterecord.Spawn()
	go func() {
		defer caller.Adopt()()
		err := read(context.WithValue(ctx, watchedRequestKey{}, true))
		c.streamReadStepForTest(beforeStreamAnswerSent)
		answered <- err
		c.streamReadStepForTest(streamAnswered)
	}()
	c.streamReadStepForTest(beforeStreamAnswerWait)
	select {
	case err := <-answered:
		return c.streamReadAnswer(ctx, conn, reports, err, false)
	default:
	}
	select {
	case err := <-answered:
		return c.streamReadAnswer(ctx, conn, reports, err, false)
	case <-reports:
		c.streamReadStepForTest(afterStreamReport)
		select {
		case err := <-answered:
			return c.streamReadAnswer(ctx, conn, reports, err, true)
		default:
			return jetStreamCallLost(c, nil)
		}
	case <-ctx.Done():
		return ctx.Err()
	}
}

// streamReadAnswer is err, the stream read's answer on conn, as its wait answers it (streamReadWatch).
// An answer nats.go gives for a close of conn (closeAnswer) while ctx runs is the request's loss
// once conn was lost: its listener has had nats.go's report of that (reported, or a report on
// reports now), or conn is closed already, as a close made before the listener was registered
// leaves it with no report. The loss lasts only on a stopped client (jetStreamCallLost). Every
// other answer is answered as it is.
func (c *Client) streamReadAnswer(ctx context.Context, conn *nats.Conn, reports <-chan nats.Status, err error, reported bool) error {
	if ctx.Err() != nil || !closeAnswer(err) {
		return err
	}
	if !reported {
		select {
		case <-reports:
			reported = true
		default:
		}
	}
	if reported || conn.IsClosed() {
		return jetStreamCallLost(c, err)
	}
	return err
}

// streamReadStepForTest runs streamReadStepHook, when a test has set it, at step of the stream
// read's wait (streamReadWatch).
func (c *Client) streamReadStepForTest(step streamReadStep) {
	if hook := streamReadStepHook.Load(); hook != nil {
		(*hook)(c, step)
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
