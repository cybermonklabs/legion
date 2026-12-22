package admit

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// reportsBackgroundEvery writes consecutive session reports and returns the stored activity.
func reportsBackgroundEvery(t *testing.T, pool *pgxpool.Pool, key string, first, stop time.Time) supervise.ActivityReport {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	defer st.Close()
	project, err := claim.ProjectToken(testProject)
	if err != nil {
		t.Fatal(err)
	}
	token, err := claim.NewToken(project, key, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	var generation int64
	if err := pool.QueryRow(ctx, `select generation from claims where token = $1`, string(token)).Scan(&generation); err != nil {
		t.Fatalf("read the launch of %s: %v", token, err)
	}
	report := func(at time.Time, running bool) {
		t.Helper()
		activity := claim.SessionActivity{At: at}
		if running {
			activity.BackgroundWork = claim.BackgroundWork{Running: true, Kinds: []string{"async-job"}}
		}
		if known, err := st.PutClaimActivity(ctx, token, uint64(generation), activity); err != nil || !known {
			t.Fatalf("the report of %s at %s: known %t, %v", token, at, known, err)
		}
	}
	for at := first; !at.After(fixedNow.Add(-time.Minute)); at = at.Add(10 * time.Minute) {
		if !stop.IsZero() && at.Equal(stop) {
			report(at, false)
			report(at.Add(time.Minute), true)
			continue
		}
		report(at, true)
	}
	activity, known, err := st.ClaimActivity(ctx, token, uint64(generation))
	if err != nil || !known {
		t.Fatalf("read the activity of %s: known %t, %v", key, known, err)
	}
	return activity
}

func TestBackgroundActivityKeepsTheStartOfItsCurrentStretch(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	oldStep := fixedNow.Add(-6 * time.Hour)
	first := fixedNow.Add(-5 * time.Hour)
	seedPhaseWorker(t, pool, "LEGION-780", "A", phase.Implementing, claim.RoleImplementer, oldStep)
	seedPhaseWorker(t, pool, "LEGION-790", "B", phase.Implementing, claim.RoleImplementer, oldStep)
	restart := first.Add(2 * time.Hour)
	runsOn := reportsBackgroundEvery(t, pool, "LEGION-780", first, time.Time{})
	beganAgain := reportsBackgroundEvery(t, pool, "LEGION-790", first, restart)
	last := fixedNow.Add(-10 * time.Minute)
	for _, tc := range []struct {
		activity supervise.ActivityReport
		since    time.Time
	}{
		{runsOn, first},
		{beganAgain, restart.Add(time.Minute)},
	} {
		if got := tc.activity; !got.Background || !got.At.Equal(last) || !got.BackgroundSince.Equal(tc.since) {
			t.Errorf("activity = %+v, want running since %s with the last report at %s", got, tc.since, last)
		}
	}
}
