package main

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/cievidence"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/nats-io/nats.go"
)

const (
	ciCopyStreamCreated = "$JS.EVENT.ADVISORY.STREAM.CREATED." + cievidence.CopiesStream
	ciCopyStreamDeleted = "$JS.EVENT.ADVISORY.STREAM.DELETED." + cievidence.CopiesStream

	ciCopyStaleEpochMetric = "envoy_listener_ci_copy_stale_epoch_answers_total"
	// staleAnswerSkew allows for skew between the listener's clock, which times
	// a read's request, and the clock of the server that created the stream.
	staleAnswerSkew = 200 * time.Millisecond
)

type ciCopyEpoch struct {
	epoch   atomic.Int64
	logger  *logging.Logger
	stale   *metrics.Counter
	conn    atomic.Pointer[nats.Conn]
	witness epochWitness

	mu   sync.Mutex
	subs [2]*nats.Subscription
}

func (c *ciCopyEpoch) Load() int64 { return c.epoch.Load() }

func openCICopyEpoch(ctx context.Context, client *bus.Client, logger *logging.Logger, stale *metrics.Counter) *ciCopyEpoch {
	epoch := &ciCopyEpoch{logger: logger, stale: stale}
	client.AddReconnectHook(epoch.bind)
	runStartStep(ciCopyEpochStep(logger), func() (struct{}, error) {
		return struct{}{}, epoch.bind(ctx, client.Connection())
	})
	return epoch
}

func ciCopyEpochStep(logger *logging.Logger) startStep {
	return startReadStep(logger, webhookListenerGrant, "CI copies stream", cievidence.CopiesStream, "open the CI copy stream identity")
}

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
		return c.ask(ctx)
	}
	defer c.mu.Unlock()
	epoch, err := c.ask(ctx)
	if err == nil {
		c.epoch.Store(epoch)
	}
	return epoch, err
}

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
	epoch, sent, err := bus.StreamEpochFromLeader(ctx, conn, cievidence.CopiesStream)
	if err == nil {
		c.reportStale(epoch, sent)
	}
	return epoch, err
}

// reportStale logs a WARN line and counts an answer that names a replaced
// stream. A server that still holds the deleted stream and counts itself its
// leader can answer with the old epoch, and then the webhook can store a
// receipt that names the old epoch and the new stream's sequence.
func (c *ciCopyEpoch) reportStale(epoch int64, sent time.Time) {
	stale, newer := c.witness.saw(epoch, sent)
	if stale == 0 {
		return
	}
	c.logger.Warn("CI copy stream identity: a read answered the epoch of a replaced stream",
		slog.Int64("stale_epoch", stale), slog.Int64("newer_epoch", newer))
	c.stale.Inc()
}

// epochWitness finds answers that name a replaced stream. An epoch is its
// stream's creation time in Unix microseconds, and a stream name exists once at
// a time, so a stream was deleted before any newer epoch was created. An answer
// with an older epoch than another answer is stale when its request was sent
// after the newer stream was created (allowing staleAnswerSkew). The witness
// keeps only the newest epoch and the last send time of a request it answered,
// so it finds a stale answer that comes before the newer epoch is seen as well
// as one that comes after; it cannot see one whose newer epoch no read answers.
type epochWitness struct {
	mu     sync.Mutex
	newest int64
	sent   time.Time
}

// saw records an answer with epoch to a request sent at sent. It returns the
// stale epoch and the newer one when an answer was stale, and 0, 0 otherwise.
func (w *epochWitness) saw(epoch int64, sent time.Time) (stale, newer int64) {
	if epoch <= 0 {
		return 0, 0
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	switch {
	case epoch == w.newest:
		if sent.After(w.sent) {
			w.sent = sent
		}
	case epoch > w.newest:
		if w.newest > 0 && w.sent.After(time.UnixMicro(epoch).Add(staleAnswerSkew)) {
			stale = w.newest
		}
		w.newest, w.sent = epoch, sent
	case sent.After(time.UnixMicro(w.newest).Add(staleAnswerSkew)):
		stale = epoch
	}
	if stale == 0 {
		return 0, 0
	}
	return stale, w.newest
}

func (c *ciCopyEpoch) logRefreshError(err error) {
	if err != nil {
		c.logger.Warn("CI copy stream identity refresh failed", slog.String("error", err.Error()))
	}
}
