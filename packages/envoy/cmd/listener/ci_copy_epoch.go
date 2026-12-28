package main

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/logging"
)

const (
	ciCopyStreamCreated = "$JS.EVENT.ADVISORY.STREAM.CREATED." + cievidence.CopiesStream
	ciCopyStreamDeleted = "$JS.EVENT.ADVISORY.STREAM.DELETED." + cievidence.CopiesStream
)

type ciCopyEpoch struct {
	epoch  atomic.Int64
	logger *logging.Logger
	conn   atomic.Pointer[nats.Conn] // Set under mu; Read loads it without the lock.

	mu   sync.Mutex // Serialize the reads that store, and ignore callbacks from a replaced connection.
	subs [2]*nats.Subscription
}

func (c *ciCopyEpoch) Load() int64 { return c.epoch.Load() }

func (c *ciCopyEpoch) bind(ctx context.Context, conn *nats.Conn) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.conn.Load() != conn {
		changed := func(*nats.Msg) {
			c.mu.Lock()
			defer c.mu.Unlock()
			if c.conn.Load() == conn {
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
		c.subs = [2]*nats.Subscription{created, deleted}
		c.conn.Store(conn)
	}
	// Send both subscriptions before STREAM.INFO so a change after the read
	// cannot fall between the startup read and the subscriptions.
	return c.read(ctx)
}

// Read asks the copy stream's leader for its epoch (0 when there is no stream)
// and returns the answer. The webhook calls it after each copy's
// acknowledgement, so it sends its own request even while another read holds
// the lock. It stores the answer only when it holds the lock, so stored answers
// keep the order of their requests. It keeps ctx's deadline: the webhook's
// answer waits for it.
func (c *ciCopyEpoch) Read(ctx context.Context) (int64, error) {
	if !c.mu.TryLock() {
		return c.epoch.Load(), nil
	}
	defer c.mu.Unlock()
	epoch, err := c.ask(ctx)
	if err == nil {
		c.epoch.Store(epoch)
	}
	return epoch, err
}

// read stores the server's answer. The caller holds mu.
func (c *ciCopyEpoch) read(ctx context.Context) error {
	epoch, err := c.ask(ctx)
	if err == nil {
		c.epoch.Store(epoch)
	}
	return err
}

func (c *ciCopyEpoch) ask(ctx context.Context) (int64, error) {
	conn := c.conn.Load()
	if conn == nil {
		return 0, fmt.Errorf("read %s stream identity: no bound connection", cievidence.CopiesStream)
	}
	ctx, cancel := context.WithTimeout(ctx, storeRequestWaitOr(3*time.Second))
	defer cancel()
	return bus.StreamEpochFromLeader(ctx, conn, cievidence.CopiesStream)
}

func (c *ciCopyEpoch) logRefreshError(err error) {
	if err != nil {
		c.logger.Warn("CI copy stream identity refresh failed", slog.String("error", err.Error()))
	}
}
