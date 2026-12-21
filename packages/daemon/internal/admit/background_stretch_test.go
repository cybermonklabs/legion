package admit

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// recordActivityFixtureProcess makes a synthetic live claim able to send its own activity.
func recordActivityFixtureProcess(t *testing.T, pool *pgxpool.Pool, token claim.Token) {
	t.Helper()
	result, err := pool.Exec(t.Context(), `update claims set locator =
		jsonb_build_object('runtime', 'tmux', 'claim', $1::text, 'incarnation', '100:1',
			'tmux', jsonb_build_object('window', '@1', 'pane', '%1'))
		where token = $1`, string(token))
	if err != nil || result.RowsAffected() != 1 {
		t.Fatalf("record process for activity fixture %s: updated %d claims, %v", token, result.RowsAffected(), err)
	}
}

// reportsBackgroundEvery writes the reports of key's worker's own session through the store's own
// call, as the activity route writes them (store.Store.PutClaimActivity): one every ten minutes
// from first to the last such moment a minute or more before the tick, each saying background
// work runs but the one at stop, which says nothing runs, and the one at restart, a minute after
// stop, which says work runs again. A zero stop writes neither. It answers the moment the
// stretch the newest report is in began.
func reportsBackgroundEvery(t *testing.T, pool *pgxpool.Pool, key string, first, stop time.Time) time.Time {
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
	recordActivityFixtureProcess(t, pool, token)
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
	since := first
	for at := first; !at.After(fixedNow.Add(-time.Minute)); at = at.Add(10 * time.Minute) {
		if !stop.IsZero() && at.Equal(stop) {
			report(at, false)
			since = at.Add(time.Minute)
			report(since, true)
			continue
		}
		report(at, true)
	}
	return since
}

// The tick names a worker whose session has reported background work running for longer than
// worker_background_hours with the moment that stretch began (record.SilentIssue.BackgroundSince,
// workflow.BackgroundStalledWorker), however often the session has reported since: one that
// reports at the end of every turn, a turn every ten minutes, leaves a newest report minutes old,
// and a bound read against it is never reached. LEGION-780's implementer has reported its job
// running every ten minutes for five hours, and is named, with the first report's moment.
//
// The control, LEGION-790, has the same five hours of reports but for one two hours in that says
// nothing runs and one a minute later that says work runs again: its stretch began then, under
// three hours ago, inside the bound, so it is not named. Both workers last stepped six hours ago,
// so both are past the silence bound, and both reports explain that quiet to the silence rule.
func TestControllerTickNamesABackgroundStalledWorkerByTheStartOfItsStretch(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := quiet(t, 2)
	admission.UseWorkerSilence(silenceBound, backgroundBound)
	registerController(t, pool)
	oldStep := fixedNow.Add(-6 * time.Hour)
	first := fixedNow.Add(-5 * time.Hour)
	seedPhaseWorker(t, pool, "LEGION-780", "A", phase.Implementing, claim.RoleImplementer, oldStep)
	runsOn := reportsBackgroundEvery(t, pool, "LEGION-780", first, time.Time{})
	seedPhaseWorker(t, pool, "LEGION-790", "B", phase.Implementing, claim.RoleImplementer, oldStep)
	began := reportsBackgroundEvery(t, pool, "LEGION-790", first, first.Add(2*time.Hour))
	if !runsOn.Equal(first) || began.Sub(first) != 2*time.Hour+time.Minute {
		t.Fatalf("premise: the stretches began at %s and %s, want %s and two hours and a minute later", runsOn, began, first)
	}

	tick(t, pool, admission, "tick-1")

	silent := tickNotice(t, pool).Silent
	if len(silent) != 1 || silent[0].Issue != "LEGION-780" || silent[0].Role != claim.RoleImplementer {
		t.Fatalf("the tick names %#v as silent, want LEGION-780's implementer alone: its job has run %s since its first report, past the %s bound, and LEGION-790's new job %s, inside it",
			silent, fixedNow.Sub(first), backgroundBound, fixedNow.Sub(began))
	}
	if named := silent[0]; !named.BackgroundSince.Equal(first) {
		t.Errorf("the tick says LEGION-780's work has run since %s, want %s, the first report of its stretch", named.BackgroundSince, first)
	}
}
