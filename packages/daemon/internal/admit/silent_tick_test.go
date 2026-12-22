package admit

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const (
	silenceBound    = 30 * time.Minute
	backgroundBound = 4 * time.Hour
)

// reportedBackground stamps the claim of key's worker with its own session's report of
// background work running, made at at and the first of its stretch, in the columns the record
// reads (record.RoleClaim ActivityAt, ActivityBackground and ActivityBackgroundSince). It is a
// write of its own for the reason steppedAt is: the daemon writes these columns by a call of their
// own (store's PutClaimActivity), which reportsBackgroundEvery drives.
func reportedBackground(t *testing.T, pool *pgxpool.Pool, key string, at time.Time) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `update claims set activity_at = $2, activity_background = true,
		activity_background_since = $2, activity_kinds = 'async-job' where issue = $1`, key, at); err != nil {
		t.Fatalf("record the background report of %s's worker: %v", key, err)
	}
}

// steppedAt stamps token's claim with the moment its agent last stepped, in the two columns the
// record reads (record.RoleClaim.Step): the step itself, and the start of the turn it was taken
// in, ten minutes before it. The turn start is the earlier of the two on purpose, so the moment
// the list names is the step's own (supervise.StepRecord.LastStep) and a read of the wrong
// column would show.
//
// It is a write of its own because the claim fixtures of this package write the claim row alone
// and these columns are written by a call of their own in the daemon too (store's PutClaimStep,
// which no write of a whole claim carries).
func steppedAt(t *testing.T, pool *pgxpool.Pool, token claim.Token, at time.Time) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `update claims set step_at = $2, turn_started_at = $3 where token = $1`,
		string(token), at, at.Add(-10*time.Minute)); err != nil {
		t.Fatalf("record the last step of the claim %s: %v", token, err)
	}
}

// The activity fixture needs a live claim in the phase its worker serves.
func seedPhaseWorker(t *testing.T, pool *pgxpool.Pool, key, rank string, stands phase.Phase, role claim.Role, lastStep time.Time) {
	t.Helper()
	working := seedQuietRoot(t, pool, key, rank, stands)
	token := putWorkerClaim(t, pool, key, key, role, working.Generation, supervise.StateReady, "")
	steppedAt(t, pool, token, lastStep)
}
