package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/logging"
)

const (
	ciCopyStreamCreated = "$JS.EVENT.ADVISORY.STREAM.CREATED." + cievidence.CopiesStream
	ciCopyStreamDeleted = "$JS.EVENT.ADVISORY.STREAM.DELETED." + cievidence.CopiesStream
)

const ciCopyEpochRead = 3 * time.Second

type ciCopyEpoch struct {
	epoch  atomic.Int64
	logger *logging.Logger
	clock  clock.Timeouts

	mu   sync.Mutex // Serialize reads, and ignore callbacks from a replaced connection.
	conn *nats.Conn
	js   nats.JetStreamContext
	subs [2]*nats.Subscription
}

func (c *ciCopyEpoch) Load() int64 { return c.epoch.Load() }

func (c *ciCopyEpoch) bind(ctx context.Context, conn *nats.Conn) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.conn != conn {
		js, err := conn.JetStream()
		if err != nil {
			return err
		}
		changed := func(*nats.Msg) {
			c.mu.Lock()
			defer c.mu.Unlock()
			if c.conn == conn {
				c.logRefreshError(c.read(context.Background()))
			}
		}
		created, err := conn.Subscribe(ciCopyStreamCreated, changed)
		if err != nil {
			return err
		}
		deleted, err := conn.Subscribe(ciCopyStreamDeleted, changed)
		if err != nil {
			_ = created.Unsubscribe()
			return err
		}
		for _, sub := range c.subs {
			if sub != nil {
				_ = sub.Unsubscribe()
			}
		}
		c.conn, c.js, c.subs = conn, js, [2]*nats.Subscription{created, deleted}
	}
	// Send both subscriptions before STREAM.INFO so a change after the read
	// cannot fall between the startup read and the subscriptions.
	return c.read(ctx)
}

func (c *ciCopyEpoch) Refresh(ctx context.Context) {
	if !c.mu.TryLock() {
		return // A refresh or connection bind is already in progress.
	}
	defer c.mu.Unlock()
	c.logRefreshError(c.read(context.WithoutCancel(ctx)))
}

func (c *ciCopyEpoch) read(ctx context.Context) error {
	ctx, cancel := clock.WithShownTimeout(c.clock, ctx, storeRequestWaitOr(ciCopyEpochRead))
	defer cancel()
	js := c.js
	info, err := bus.AgainWhileNoLeader(ctx, c.conn, cievidence.CopiesStream+" STREAM.INFO", func() (*nats.StreamInfo, error) {
		return js.StreamInfo(cievidence.CopiesStream, nats.Context(ctx))
	})
	if errors.Is(err, nats.ErrStreamNotFound) {
		c.epoch.Store(0)
		return nil
	}
	if err != nil {
		return fmt.Errorf("read %s stream identity: %w", cievidence.CopiesStream, err)
	}
	if epoch := bus.StreamEpoch(info.Created); epoch > 0 {
		c.epoch.Store(epoch)
		return nil
	}
	return fmt.Errorf("%s stream info has no valid creation time", cievidence.CopiesStream)
}

func (c *ciCopyEpoch) logRefreshError(err error) {
	if err != nil {
		c.logger.Warn("CI copy stream identity refresh failed", slog.String("error", err.Error()))
	}
}
