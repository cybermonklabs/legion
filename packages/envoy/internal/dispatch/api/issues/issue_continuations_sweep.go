package issues

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const issueContinuationSweepLimit = 1000

func SweepIssueContinuations(ctx context.Context, pool *store.Pool) error {
	if core.SweepStopped(ctx) {
		return core.ErrSweepCutoff
	}
	_, err := pool.Exec(ctx, `
		delete from issue_continuations where id in (
			select id from issue_continuations
			where expires_at <= now()
			order by expires_at
			limit $1)
	`, issueContinuationSweepLimit)
	return err
}
