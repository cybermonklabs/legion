package store

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
)

// ClosingFence is the broker's fence of one closing state of a project: the project, the closing
// state's start as Dispatch named it, and when the broker wrote the fence, on its database's clock.
type ClosingFence struct {
	Project      string
	ClosingSince time.Time
	FencedAt     time.Time
}

// FenceClosing writes the fence of project's closing state closingSince (0058's closing_fences)
// and answers it once it has committed. It takes the project's exclusive count lock first
// (oauthstore.LockDeveloperBoxCount), so it waits for every mint that holds the project's shared
// lock and writes the fence only after each of them has committed or rolled back: a mint that
// started before the fence has its token stored before the fence, where the count reads it, or
// takes its lock after the fence and finds it (oauthstore.Store.FencedAfter). A second fence of
// the same project and closing state writes nothing and answers the row it finds, with its first
// fenced_at.
func (s *Store) FenceClosing(ctx context.Context, project string, closingSince time.Time) (ClosingFence, error) {
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return ClosingFence{}, fmt.Errorf("begin the closing fence of %s: %w", project, err)
	}
	defer tx.Rollback(ctx)
	if err := oauthstore.LockDeveloperBoxCount(ctx, tx, project); err != nil {
		return ClosingFence{}, fmt.Errorf("lock the closing fence of %s: %w", project, err)
	}
	fence := ClosingFence{Project: project}
	if err := tx.QueryRow(ctx, `with written as (
			insert into closing_fences (project, closing_since) values ($1, $2)
			on conflict (project, closing_since) do nothing
			returning closing_since, fenced_at)
		select closing_since, fenced_at from written
		union all
		select closing_since, fenced_at from closing_fences where project = $1 and closing_since = $2
		limit 1`, project, closingSince).Scan(&fence.ClosingSince, &fence.FencedAt); err != nil {
		return ClosingFence{}, fmt.Errorf("write the closing fence of %s: %w", project, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return ClosingFence{}, fmt.Errorf("commit the closing fence of %s: %w", project, err)
	}
	return fence, nil
}
