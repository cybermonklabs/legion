package daemon

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/backoff"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/wakepace"
)

const wakeWriteRetry = 15 * time.Second

func writeAgainUntilMade(ctx context.Context, wait time.Duration, write func(context.Context) error, failed func(error)) {
	for backoff.Sleep(ctx, wait) == nil {
		err := write(ctx)
		if err == nil || ctx.Err() != nil {
			return
		}
		failed(err)
	}
}

type catchUpPacing struct {
	ctx   context.Context
	pool  *store.Pool
	pacer *wakepace.Pacer
	now   func() time.Time
	wake  func(string, record.OutboxKind)
	log   *slog.Logger
	retry time.Duration

	mu     sync.Mutex
	places map[int64]*wakepace.Place
}

func (p *catchUpPacing) hold(id int64, issue string) {
	join := func(ctx context.Context) error {
		_, err := p.join(ctx, id, issue)
		return err
	}
	p.again("queue a held catch-up", id, issue, join(p.ctx), join)
}

func (p *catchUpPacing) again(what string, id int64, issue string, err error, write func(context.Context) error) {
	if err == nil || p.ctx.Err() != nil {
		return
	}
	retry := cmp.Or(p.retry, wakeWriteRetry)
	failed := func(err error) {
		p.log.Warn("wake: could not "+what+"; trying again", "row", id, "issue", issue, "in", retry, "error", err)
	}
	failed(err)
	go writeAgainUntilMade(p.ctx, retry, write, failed)
}

func (p *catchUpPacing) join(ctx context.Context, id int64, issue string) (bool, error) {
	if p.pacer == nil {
		return p.release(ctx, id, issue, record.CatchUpLetOut{At: p.now()})
	}
	p.mu.Lock()
	if _, joining := p.places[id]; joining {
		p.mu.Unlock()
		return false, nil
	}
	if p.places == nil {
		p.places = make(map[int64]*wakepace.Place)
	}
	p.places[id] = nil
	p.mu.Unlock()

	read, cancel := context.WithTimeout(pg.Worker(ctx, pg.ClassSupervise), readyReleaseTimeout)
	held, err := store.ReadOnly(read, p.pool, "read whether a catch-up is still held", func(ctx context.Context, tx pgx.Tx) (bool, error) {
		return record.CatchUpHeld(ctx, tx, id)
	})
	cancel()
	p.mu.Lock()
	_, joining := p.places[id]
	if err != nil || !held || !joining {
		delete(p.places, id)
		p.mu.Unlock()
		return false, err
	}
	place := p.pacer.Join(wakepace.Second)
	p.places[id] = place
	p.mu.Unlock()

	joined := place.Joined()
	letOut := func(let wakepace.Let) {
		out := record.CatchUpLetOut{At: let.At, Turns: let.Turns, Late: let.Late}
		if joined.Waited {
			out.Due = joined.Due
			out.PassedBy, out.LeftAhead = place.Waited()
		}
		p.letOut(id, issue, out)
	}
	if let, out := place.Bind(letOut); out {
		letOut(let)
	}
	return true, nil
}

func (p *catchUpPacing) letOut(id int64, issue string, out record.CatchUpLetOut) {
	release := func(ctx context.Context) error {
		if _, err := p.release(ctx, id, issue, out); err != nil {
			return err
		}
		p.drop([]int64{id})
		return nil
	}
	p.again("let out a held catch-up", id, issue, release(p.ctx), release)
}

func (p *catchUpPacing) release(ctx context.Context, id int64, issue string, out record.CatchUpLetOut) (bool, error) {
	ctx, cancel := context.WithTimeout(pg.Worker(ctx, pg.ClassSupervise), readyReleaseTimeout)
	defer cancel()
	var moved bool
	err := store.Transact(ctx, p.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		moved, err = record.ReleaseHeldCatchUp(ctx, tx, id, out)
		if moved && p.wake != nil {
			pg.OnCommit(ctx, func() { p.wake(issue, record.OutboxKindNotice) })
		}
		return err
	})
	return moved && err == nil, err
}

func (p *catchUpPacing) drop(ids []int64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, id := range ids {
		if place := p.places[id]; place != nil {
			place.Leave()
		}
		delete(p.places, id)
	}
}

func (p *catchUpPacing) estimate(id int64) time.Time {
	if p == nil {
		return time.Time{}
	}
	p.mu.Lock()
	place := p.places[id]
	p.mu.Unlock()
	if place == nil {
		return time.Time{}
	}
	return place.Estimate()
}

func (p *catchUpPacing) restore(ctx context.Context, records record.Store, project string) error {
	rows, err := store.ReadOnly(ctx, p.pool, "read held catch-ups", func(ctx context.Context, tx pgx.Tx) ([]record.OutboxRow, error) {
		return records.WaitingNotices(ctx, tx, project, record.CatchUpHeldAt.Add(-time.Microsecond))
	})
	if err != nil {
		return err
	}
	for _, row := range rows {
		if !record.CatchUpIsHeld(row.NextAt) {
			continue
		}
		restored, err := p.join(ctx, row.ID, row.Issue)
		if err != nil {
			return fmt.Errorf("restore held catch-up %d: %w", row.ID, err)
		}
		if !restored {
			continue
		}
		attrs := []any{"row", row.ID, "issue", row.Issue}
		if payload, err := record.DecodeOutboxPayload(row); err != nil {
			attrs = append(attrs, "payloadError", err.Error())
		} else if notice, ok := payload.(record.Notice); ok {
			attrs = append(attrs, "heldFrom", notice.PacedFrom)
		}
		p.log.Info("wake: restored a held catch-up into the pacing", attrs...)
	}
	return nil
}
