package bus

import (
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

func (c *Client) runEventWork(work func()) {
	c.eventWork.Add(1)
	go func() {
		defer c.eventWork.Done()
		work()
	}()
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
		if waiting := c.closeSettleWaiting; waiting != nil {
			waiting()
		}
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
