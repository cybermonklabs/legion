// Package lossnotes sends the secrets broker the notes of lost access that package access writes, each
// until the broker has said yes to it.
package lossnotes

import (
	"context"
	"fmt"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/cipherwire"
	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/apirefusal"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
)

// OldestMetric is the gauge of the age, in whole seconds, of the oldest note that the broker has not said
// yes to, and of the last good read of the notes where that found none. So it also rises while the notes
// cannot be read. A process that runs the sender serves it from its start.
const OldestMetric = "envoy_dispatch_access_loss_oldest_seconds"

const (
	lookEvery        = time.Second
	failureLineEvery = time.Minute
	statementTimeout = 5 * time.Second
	// unsentKept outlasts every token, so an older note has nothing left to end.
	unsentKept = 24 * time.Hour
)

// Broker is the secrets broker, as cipher.Client calls it. TellLosses answers nil where the broker said
// yes to each of losses.
type Broker interface {
	TellLosses(ctx context.Context, losses cipherwire.AccessLosses) error
}

type sender struct {
	pool   *store.Pool
	broker Broker
	clock  clock.Clock
	// since is when the oldest note was written, or when the notes were last read if none is left.
	since       atomic.Pointer[time.Time]
	failureLine time.Time
}

// Run sends the notes until ctx ends. Several processes can run it at once: the broker takes a note that
// comes again. With a nil broker, which is a server with none set, it only deletes notes older than
// unsentKept. The younger ones stay and OldestMetric shows them, so a missing setting is noticed.
func Run(ctx context.Context, pool *store.Pool, broker Broker, registry *metrics.Registry) {
	newSender(pool, broker, clock.Real(), registry).run(ctx)
}

func newSender(pool *store.Pool, broker Broker, c clock.Clock, registry *metrics.Registry) *sender {
	s := &sender{pool: pool, broker: broker, clock: c}
	started := c.Now()
	s.since.Store(&started)
	registry.NewGaugeFunc(OldestMetric,
		"The age of the oldest note of lost access that the secrets broker has not said yes to, or where there is none the time since the notes were last read.", s.oldestSeconds)
	return s
}

func (s *sender) oldestSeconds() int64 {
	return int64(max(s.clock.Now().Sub(*s.since.Load()), 0) / time.Second)
}

func (s *sender) run(ctx context.Context) {
	step := s.send
	if s.broker == nil {
		slog.Info("dispatch: no secrets broker is set, so none is told of lost access", "setting", "DISPATCH_AGENT_SECRETS_URL")
		step = s.forget
	}
	for {
		full, err := step(ctx)
		if err == nil {
			s.failureLine = time.Time{}
		} else if now := s.clock.Now(); ctx.Err() == nil && now.Sub(s.failureLine) >= failureLineEvery {
			s.failureLine = now
			slog.Warn("dispatch: the secrets broker is not told of lost access",
				append([]any{"oldest_seconds", s.oldestSeconds()}, apirefusal.LogFields(err)...)...)
		}
		if !full && s.clock.Sleep(ctx, lookEvery) != nil {
			return
		}
	}
}

// forget takes the place of send where no broker is set.
func (s *sender) forget(ctx context.Context) (full bool, err error) {
	deleting, end := s.clock.WithTimeout(ctx, statementTimeout)
	defer end()
	if _, err := s.pool.Exec(deleting, `delete from access_losses where recorded_at < $1`, s.clock.Now().Add(-unsentKept)); err != nil {
		return false, fmt.Errorf("delete the old notes of lost access: %w", err)
	}
	_, _, err = s.read(ctx)
	return false, err
}

// send sends the oldest notes in one request and deletes exactly those once the broker has said yes. It
// answers whether the request was full, since more can wait then.
func (s *sender) send(ctx context.Context) (full bool, err error) {
	losses, readAt, err := s.read(ctx)
	if err != nil || len(losses) == 0 {
		return false, err
	}
	if err := s.broker.TellLosses(ctx, cipherwire.AccessLosses{Losses: losses}); err != nil {
		return false, err
	}
	sent := make([]string, len(losses))
	for i, loss := range losses {
		sent[i] = loss.ID
	}
	deleting, end := s.clock.WithTimeout(ctx, statementTimeout)
	defer end()
	if _, err := s.pool.Exec(deleting, `delete from access_losses where id = any($1::uuid[])`, sent); err != nil {
		return false, fmt.Errorf("delete the notes that the secrets broker said yes to: %w", err)
	}
	s.since.Store(&readAt)
	return len(losses) == cipherwire.MaxAccessLosses, nil
}

// read reads the oldest notes and sets since by them. readAt is from just before.
func (s *sender) read(ctx context.Context) (losses []cipherwire.AccessLoss, readAt time.Time, err error) {
	readAt = s.clock.Now()
	reading, end := s.clock.WithTimeout(ctx, statementTimeout)
	defer end()
	rows, err := s.pool.Query(reading, `
		select id::text, person, project, limited, recorded_at from access_losses order by recorded_at, id limit $1
	`, cipherwire.MaxAccessLosses)
	if err == nil {
		losses, err = pgx.CollectRows(rows, pgx.RowToStructByPos[cipherwire.AccessLoss])
	}
	if err != nil {
		return nil, readAt, fmt.Errorf("read the notes of lost access: %w", err)
	}
	if len(losses) == 0 {
		s.since.Store(&readAt)
	} else {
		s.since.Store(&losses[0].RecordedAt)
	}
	return losses, readAt, nil
}
