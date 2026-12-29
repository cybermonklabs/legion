package bus

import (
	"context"
	"errors"
	"fmt"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/eventline"
)

func (c *Client) StreamExists(ctx context.Context) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	answer := make(chan error, 1)
	reading := retainRequest(ctx, c.severableConn())
	if reading.refused {
		return false, nats.ErrConnectionClosed
	}
	go func() {
		defer reading.returned()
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
		answer <- c.streamReadWatch(reading.context(ctx), conn, js)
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
			return false, fmt.Errorf("%w: %w", nats.ErrJetStreamNotEnabled, err)
		default:
			return false, err
		}
	}
}

func (c *Client) streamReadWatch(ctx context.Context, conn *nats.Conn, js nats.JetStreamContext) error {
	read := func(ctx context.Context) error {
		_, err := js.StreamInfo(Stream, nats.Context(ctx))
		eventline.APIError("Client.streamReadWatch", "STREAM.INFO", err)
		return err
	}
	reports, err := conn.StatusChangedWithContext(ctx, nats.RECONNECTING, nats.DISCONNECTED, nats.CLOSED)
	if err != nil {
		return err
	}
	defer func() {
		retiring := retainRequest(ctx, conn)
		if retiring.refused {
			conn.RemoveStatusListener(reports)
			return
		}
		go func() {
			defer retiring.returned()
			conn.RemoveStatusListener(reports)
		}()
	}()
	if err := ctx.Err(); err != nil {
		return err
	}
	answered := make(chan error, 1)
	reading := retainRequest(ctx, conn)
	if reading.refused {
		return nats.ErrConnectionClosed
	}
	go func() {
		defer reading.returned()
		err := read(reading.context(context.WithValue(ctx, watchedRequestKey{}, true)))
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

func (c *Client) streamReadStepForTest(step streamReadStep) {
	if hook := streamReadStepHook.Load(); hook != nil {
		(*hook)(c, step)
	}
}

func (c *Client) AwaitConnected(ctx context.Context) bool {
	if ctx.Err() != nil {
		return false
	}
	connected := make(chan struct{}, 1)
	waiting := retainRequest(ctx, nil)
	go func() {
		defer waiting.returned()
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
