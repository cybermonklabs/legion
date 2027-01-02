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

	"github.com/sjawhar/envoy/cipherwire"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/metrics"
)

// OldestMetric is the age in whole seconds of the oldest note known to wait for the broker.
// A failed read keeps that note's recorded time. The sender reports zero when it knows of no
// waiting note.
const OldestMetric = "envoy_dispatch_access_loss_oldest_seconds"

const (
	lookEvery        = time.Second
	failureLineEvery = time.Minute
	statementTimeout = 5 * time.Second
	// unsentKept outlasts every token, so an older note has nothing left to end.
	unsentKept = 24 * time.Hour
)

// Broker is the secrets broker, as ciphercontrol.Approver calls it. TellLosses answers nil where the
// broker said yes to each of losses.
type Broker interface {
	TellLosses(ctx context.Context, losses cipherwire.AccessLosses) error
}

type sender struct {
	pool         *store.Pool
	broker       Broker
	clock        clock.Clock
	oldest       atomic.Pointer[time.Time]
	acknowledged map[string]struct{}
	failureLine  time.Time
}

// Run sends the notes until ctx ends. Several processes can run it at once: the broker takes a note that
// comes again. With a nil broker, which is a server with none set, it only deletes notes older than
// unsentKept. The younger ones stay and OldestMetric shows them, so a missing setting is noticed.
func Run(ctx context.Context, pool *store.Pool, broker Broker, registry *metrics.Registry) {
	newSender(pool, broker, clock.Real(), registry).run(ctx)
}

func newSender(pool *store.Pool, broker Broker, c clock.Clock, registry *metrics.Registry) *sender {
	s := &sender{pool: pool, broker: broker, clock: c}
	registry.NewGaugeFunc(OldestMetric,
		"The age in seconds of the oldest access-loss note known to wait for the broker.", s.oldestSeconds)
	return s
}

func (s *sender) oldestSeconds() int64 {
	recordedAt := s.oldest.Load()
	if recordedAt == nil {
		return 0
	}
	return int64(max(s.clock.Now().Sub(*recordedAt), 0) / time.Second)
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
	_, err = s.read(ctx)
	return false, err
}

// send sends the first notes in one request and deletes exactly those once the broker has said yes. It
// answers whether more can wait. A broker from before the notes of agent tokens refuses a request with
// one of them, so these come last (read) and in a request of their own, and hold up no other note.
func (s *sender) send(ctx context.Context) (full bool, err error) {
	losses, err := s.read(ctx)
	if err != nil || len(losses) == 0 {
		return false, err
	}
	batchSize := 1
	for batchSize < min(len(losses), cipherwire.MaxAccessLosses) && (losses[batchSize].AgentToken == "") == (losses[0].AgentToken == "") {
		batchSize++
	}
	batch := losses[:batchSize:batchSize]
	if err := s.broker.TellLosses(ctx, cipherwire.AccessLosses{Losses: batch}); err != nil {
		return false, err
	}
	s.setOldestWaiting(losses[batchSize:])
	sent := make([]string, batchSize)
	for i, loss := range batch {
		sent[i] = loss.ID
	}
	deleting, end := s.clock.WithTimeout(ctx, statementTimeout)
	defer end()
	if _, err := s.pool.Exec(deleting, `delete from access_losses where id = any($1::uuid[])`, sent); err != nil {
		if s.acknowledged == nil {
			s.acknowledged = make(map[string]struct{}, len(sent))
		}
		for _, id := range sent {
			s.acknowledged[id] = struct{}{}
		}
		return false, fmt.Errorf("delete the notes that the secrets broker said yes to: %w", err)
	}
	for _, id := range sent {
		delete(s.acknowledged, id)
	}
	return batchSize == cipherwire.MaxAccessLosses || batchSize < len(losses), nil
}

func (s *sender) read(ctx context.Context) (losses []cipherwire.AccessLoss, err error) {
	reading, end := s.clock.WithTimeout(ctx, statementTimeout)
	defer end()
	readLimit := cipherwire.MaxAccessLosses + len(s.acknowledged) + 1
	rows, err := s.pool.Query(reading, `
		select id::text, person, project, limited, agent_token, recorded_at from access_losses
		order by agent_token <> '', recorded_at, id limit $1
	`, readLimit)
	if err == nil {
		losses, err = pgx.CollectRows(rows, pgx.RowToStructByPos[cipherwire.AccessLoss])
	}
	if err != nil {
		return nil, fmt.Errorf("read the notes of lost access: %w", err)
	}
	if len(losses) < readLimit && len(s.acknowledged) > 0 {
		remaining := make(map[string]struct{})
		for _, loss := range losses {
			if _, acknowledged := s.acknowledged[loss.ID]; acknowledged {
				remaining[loss.ID] = struct{}{}
			}
		}
		s.acknowledged = remaining
	}
	s.setOldestWaiting(losses)
	return losses, nil
}

func (s *sender) setOldestWaiting(losses []cipherwire.AccessLoss) {
	var oldest *time.Time
	for _, loss := range losses {
		if _, acknowledged := s.acknowledged[loss.ID]; !acknowledged && (oldest == nil || loss.RecordedAt.Before(*oldest)) {
			oldest = &loss.RecordedAt
		}
	}
	s.oldest.Store(oldest)
}
