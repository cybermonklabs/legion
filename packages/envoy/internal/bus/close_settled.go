package bus

import (
	"context"
	"log/slog"
	"time"

	"github.com/nats-io/nats.go"
)

const failedStartCloseBound = connectTimeout

type closeWatch struct {
	conn    *nats.Conn
	handled chan struct{}
	written <-chan struct{}
}

func (c *Client) eventContext() context.Context {
	c.eventsMu.Lock()
	defer c.eventsMu.Unlock()
	if c.eventsCtx == nil {
		c.eventsCtx, c.endEventsCtx = context.WithCancel(context.Background())
	}
	return c.eventsCtx
}

// EndEvents ends the client's reconnect and closed callback work before its connection is
// captured (CaptureClose): it fences replacement dials, refuses later callback work, cancels the
// work running and waits until each callback worker has returned. A lower call such a worker
// left on its connection stays on that connection's transport owner.
func (c *Client) EndEvents() {
	c.dialAdmission.mu.Lock()
	c.fenceDialsLocked()
	c.dialAdmission.mu.Unlock()
	c.events.stop()
	c.eventContext()
	c.eventsMu.Lock()
	end := c.endEventsCtx
	c.eventsMu.Unlock()
	end()
	c.events.join()
}

func (c *Client) runEventWork(work func(context.Context)) bool {
	ctx := c.eventContext()
	held := c.events.admit(ctx)
	if held == nil {
		return false
	}
	c.eventWork.Add(1)
	go func() {
		defer c.eventWork.Done()
		defer held.release()
		work(ctx)
	}()
	return true
}

func (c *Client) closeHandled(nc *nats.Conn, written <-chan struct{}) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.lastClosed, c.lastClosedWritten = nc, written
	if c.closeWatch != nil && c.closeWatch.conn == nc {
		c.closeWatch.written = written
		close(c.closeWatch.handled)
		c.closeWatch = nil
	}
}

func (c *Client) closeFailedStart() {
	c.closeSettled(c.Connection(), c.Close)
}

func (c *Client) closeSettled(nc *nats.Conn, closeIt func()) {
	var watch *closeWatch
	if nc != nil {
		watch = &closeWatch{conn: nc, handled: make(chan struct{})}
		c.mu.Lock()
		if c.lastClosed == nc {
			watch.written = c.lastClosedWritten
			close(watch.handled)
		} else {
			c.closeWatch = watch
		}
		c.mu.Unlock()
	}
	closeIt()
	limit := failedStartCloseBound
	if c.closeSettleBound > 0 {
		limit = c.closeSettleBound
	}
	bound := time.NewTimer(limit)
	defer bound.Stop()
	if watch != nil {
		select {
		case <-watch.handled:
		case <-bound.C:
			c.log().Warn("envoy nats a failed start's connection close was not handled in time; the start goes on",
				slog.String("name", c.name), slog.Duration("bound", limit))
			return
		}
	}
	settled := make(chan struct{})
	go func() {
		c.eventWork.Wait()
		close(settled)
	}()
	select {
	case <-settled:
	case <-bound.C:
		c.log().Warn("envoy nats a failed start's recovery did not end in time; the start goes on",
			slog.String("name", c.name), slog.Duration("bound", limit))
		return
	}
	if watch != nil {
		select {
		case <-watch.written:
		case <-bound.C:
			c.log().Warn("envoy nats a failed start's connection lines were not written in time; the start goes on",
				slog.String("name", c.name), slog.Duration("bound", limit))
		}
	}
}
