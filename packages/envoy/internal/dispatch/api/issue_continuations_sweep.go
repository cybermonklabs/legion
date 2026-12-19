package api

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// issueContinuationSweepLimit is the most continuations one pass of the sweep deletes, as
// searchRecordSweepLimit bounds the search record sweep's, so no statement on the tables runs
// long: at one pass a minute (MaintenanceSweepInterval) the sweep deletes up to 1.44 million
// continuations a day.
const issueContinuationSweepLimit = 1000

// sweepIssueContinuations deletes, in one statement, at most 1,000 (issueContinuationSweepLimit)
// of the continuations whose expires_at is at or before the database's now(), the oldest first, on
// their index (issue_continuations_expires_at), and their key rows with them (on delete cascade).
// A pass that finds more leaves them to the next, a minute later. The database's clock is the one
// both a continuation's expires_at and a later page's check of it are read on
// (dispatch://INFRA-7641/spec, "Expiry"), and a later page judges the expiry itself, so no read
// waits for this delete: a token whose row is gone still answers that its list has expired.
func sweepIssueContinuations(ctx context.Context, pool *store.Pool) error {
	_, err := pool.Exec(ctx, `
		delete from issue_continuations where id in (
			select id from issue_continuations
			where expires_at <= now()
			order by expires_at
			limit $1)
	`, issueContinuationSweepLimit)
	return err
}
