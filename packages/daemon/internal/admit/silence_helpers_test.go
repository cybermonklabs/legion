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

func reportedBackground(t *testing.T, pool *pgxpool.Pool, key string, at time.Time) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `update claims set activity_at = $2, activity_background = true,
		activity_background_since = $2, activity_kinds = 'async-job' where issue = $1`, key, at); err != nil {
		t.Fatalf("record the background report of %s's worker: %v", key, err)
	}
}

func steppedAt(t *testing.T, pool *pgxpool.Pool, token claim.Token, at time.Time) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `update claims set step_at = $2, turn_started_at = $3 where token = $1`,
		string(token), at, at.Add(-10*time.Minute)); err != nil {
		t.Fatalf("record the last step of the claim %s: %v", token, err)
	}
}

func seedPhaseWorker(t *testing.T, pool *pgxpool.Pool, key, rank string, stands phase.Phase, role claim.Role, lastStep time.Time) {
	t.Helper()
	working := seedQuietRoot(t, pool, key, rank, stands)
	token := putWorkerClaim(t, pool, key, key, role, working.Generation, supervise.StateReady, "")
	steppedAt(t, pool, token, lastStep)
}
