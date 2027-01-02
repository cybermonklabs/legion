package bus

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/consumernames"
	"github.com/cybermonklabs/legion/packages/envoy/natscred"
)

var ErrConvertedStore = errors.New("bus: the selection bucket says the cutover converted every session consumer to a fresh name")

var ErrMarkerUnread = fmt.Errorf("bus: the cutover marker %s of the selection bucket %s has not been read on this NATS connection", consumernames.SentinelKey, consumernames.SessionBucket)

var ErrMarkerRead = fmt.Errorf("bus: read the cutover marker %s of the selection bucket %s before running fixed names", consumernames.SentinelKey, consumernames.SessionBucket)

type markerGate struct {
	mu         sync.Mutex
	conn       *nats.Conn
	reconnects uint64
	renewal    natscred.Renewal
	reading    *markerRead
}

type markerRead struct {
	conn       *nats.Conn
	reconnects uint64
	done       chan struct{}
	err        error
}

func (r *markerRead) sentOn(conn *nats.Conn) bool {
	return conn != nil && r.conn == conn && conn.Stats().Reconnects == r.reconnects
}

type markerState int

const (
	markerOpen markerState = iota
	markerShut
	markerLeftShut
)

func (g *markerGate) stateOn(conn *nats.Conn, last *markerRead) markerState {
	if g.admits(conn) == nil {
		return markerOpen
	}
	if last == nil || !last.sentOn(conn) {
		return markerShut
	}
	switch conn.Status() {
	case nats.CONNECTED, nats.DRAINING_SUBS, nats.DRAINING_PUBS:
		return markerLeftShut
	}
	return markerShut
}

func connectionNow(conn *nats.Conn) (uint64, bool) {
	if conn == nil || conn.Status() != nats.CONNECTED {
		return 0, false
	}
	return conn.Stats().Reconnects, true
}

func (g *markerGate) openFor(conn *nats.Conn, reconnects uint64) {
	if now, ok := connectionNow(conn); !ok || now != reconnects {
		return
	}
	renewal := natscred.Renewals(conn)
	g.mu.Lock()
	defer g.mu.Unlock()
	g.conn, g.reconnects, g.renewal = conn, reconnects, renewal
}

func (g *markerGate) admits(conn *nats.Conn) error {
	g.mu.Lock()
	open, reconnects := g.conn, g.reconnects
	g.mu.Unlock()
	if open == nil || open != conn {
		return ErrMarkerUnread
	}
	if now, ok := connectionNow(conn); !ok || now != reconnects {
		return ErrMarkerUnread
	}
	return nil
}

func (g *markerGate) shutByRenewal(conn *nats.Conn) bool {
	g.mu.Lock()
	open, renewal := g.conn, g.renewal
	g.mu.Unlock()
	return open != nil && open == conn && natscred.Renewals(conn).Since(renewal)
}

func (c *Client) GateOnMarker(converted func(error)) {
	gate := &markerGate{}
	if !c.marker.CompareAndSwap(nil, gate) {
		return
	}
	c.AddReconnectHook(func(ctx context.Context, _ *nats.Conn) error {
		err := c.ReadMarker(ctx)
		switch {
		case err == nil, errors.Is(err, ErrConsumerNotGranted):
			return nil
		case errors.Is(err, ErrConvertedStore):
			if converted != nil {
				converted(err)
			}
			return nil
		}
		return err
	})
}

func (c *Client) ReadMarker(ctx context.Context) error {
	conn := c.Connection()
	reconnects, connected := connectionNow(conn)
	state, err := c.SelectionStore().State(ctx)
	switch {
	case errors.Is(err, consumernames.ErrNoStore):
		err = nil
	case errors.Is(err, ErrPublishDenied):
		err = fmt.Errorf("%w: %w", ErrConsumerNotGranted, err)
	case err != nil:
		return fmt.Errorf("%w: %w", ErrMarkerRead, err)
	case state.Cutover == consumernames.CutoverDone:
		return fmt.Errorf("%w: %s=%s runs today's fixed names, and the bucket %s holds fresh ones: set %s=%s", ErrConvertedStore, consumernames.ModeEnvVar, consumernames.ModeFixed, consumernames.SessionBucket, consumernames.ModeEnvVar, consumernames.ModeFresh)
	}
	if gate := c.marker.Load(); gate != nil && connected {
		gate.openFor(conn, reconnects)
	}
	return err
}

func (c *Client) MarkerUnread() error {
	if gate := c.marker.Load(); gate != nil {
		return gate.admits(c.Connection())
	}
	return nil
}

func (c *Client) markerUnreadWithin(ctx context.Context, conn *nats.Conn) error {
	gate := c.marker.Load()
	if gate == nil {
		return nil
	}
	err := c.gateWithin(ctx, gate, conn)
	if !c.markerReadAfterRenewal(ctx, gate, conn, err) {
		return err
	}
	return c.gateWithin(ctx, gate, conn)
}

func (c *Client) gateWithin(ctx context.Context, gate *markerGate, conn *nats.Conn) error {
	err, answered := readHeldWithin(ctx, c.lockHeld(ctx), conn, func() error { return gate.admits(conn) })
	if !answered {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("%w: %w", ErrMarkerUnread, err)
		}
		return c.lostOrClosed(nil, true)
	}
	return err
}

func (c *Client) markerUnreadAfterRenewal(ctx context.Context) error {
	gate := c.marker.Load()
	if gate == nil {
		return nil
	}
	conn := c.Connection()
	err := gate.admits(conn)
	if !c.markerReadAfterRenewal(ctx, gate, conn, err) {
		return err
	}
	return c.gateWithin(ctx, gate, conn)
}

func (c *Client) markerReadAfterRenewal(ctx context.Context, gate *markerGate, conn *nats.Conn, err error) bool {
	return errors.Is(err, ErrMarkerUnread) && ctx.Err() == nil && gate.shutByRenewal(conn) && c.openMarker(ctx, c.lockHeld(ctx)) == nil
}

func (c *Client) OpenMarker(ctx context.Context) error {
	return c.openMarker(ctx, false)
}

func (c *Client) openMarker(ctx context.Context, held bool) error {
	gate := c.marker.Load()
	if gate == nil {
		return nil
	}
	connected := c.ensureConnWithContext
	if held {
		connected = c.connForRequest
	}
	var last *markerRead
	for {
		conn, waited := c.Connection(), last
		state, answered := readHeldWithin(ctx, held, conn, func() markerState { return gate.stateOn(conn, waited) })
		switch {
		case !answered && ctx.Err() != nil:
			return fmt.Errorf("%w: %w", ErrMarkerUnread, ctx.Err())
		case !answered:
			return ErrMarkerUnread
		case state == markerOpen:
			return nil
		case state == markerLeftShut:
			if last.err != nil {
				return fmt.Errorf("%w: %w", ErrMarkerUnread, last.err)
			}
			return ErrMarkerUnread
		}
		if err := connected(ctx); err != nil {
			return fmt.Errorf("%w: %w", ErrMarkerUnread, err)
		}
		last = gate.join(c)
		select {
		case <-last.done:
		case <-ctx.Done():
			return fmt.Errorf("%w: %w", ErrMarkerUnread, ctx.Err())
		}
	}
}

func (g *markerGate) join(c *Client) *markerRead {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.reading == nil {
		g.reading = &markerRead{done: make(chan struct{})}
		go c.sendMarkerRead(g, g.reading)
	}
	return g.reading
}

func (c *Client) sendMarkerRead(g *markerGate, read *markerRead) {
	read.conn = c.Connection()
	if read.conn != nil {
		read.reconnects = read.conn.Stats().Reconnects
	}
	ctx, cancel := c.whileConnected(read.conn)
	read.err = c.ReadMarker(ctx)
	cancel()
	g.mu.Lock()
	g.reading = nil
	g.mu.Unlock()
	close(read.done)
}

func (s *SessionConsumers) OpenMarker(ctx context.Context) error {
	return s.client.OpenMarker(ctx)
}
