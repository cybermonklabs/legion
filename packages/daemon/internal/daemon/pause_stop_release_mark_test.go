package daemon

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workerevent"
)

// Two stops of one pod's roles that meet while the issue's release mark stands each lock the mark
// for share before the issue's lock lets one of them on (projectPause.stopTx). A third holder of
// the issue's lock keeps both waiting there with the mark held, as a hold's end or a third stop
// does. The stop let on first writes its claim released with a session, which it keeps for the
// release's record to name in a release event (store's queueClaimWorker, queuePodReleased). Were
// that a write of the mark's own row, it would wait for the other stop's share lock while the other
// waits for the issue's lock the first holds, and PostgreSQL would end one stop as a deadlock
// (SQLSTATE 40P01). Both stops land, and the release's record queues the release event of both
// sessions.
func TestTwoStopsOfOnePodWhileItsReleaseMarkStandsBothLand(t *testing.T) {
	t.Parallel()
	roles := []claim.Role{claim.RoleImplementer, claim.RoleTester}
	r := newPauseRig(t, roles...)
	held := r.pauseLegion()
	if _, err := r.pool.Exec(r.ctx, `insert into issue_releases
		(project, issue, generation, first_row, boundary_row, last_row, started_row, role, marked_at)
		values ('legion', $1, 1, 18, 20, 22, 0, $2, now())`, pauseIssue, string(claim.RoleImplementer)); err != nil {
		t.Fatalf("mark the release of %s: %v", pauseIssue, err)
	}
	var mu sync.Mutex
	var events []workerevent.Event
	r.st.PublishWorkerEvents(func(_ context.Context, _ pgx.Tx, event workerevent.Event) error {
		mu.Lock()
		defer mu.Unlock()
		events = append(events, event)
		return nil
	})

	holder, err := r.pool.BeginTx(r.ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(r.ctx) }()
	if err := store.LockIssueForPause(r.ctx, holder, pauseIssue); err != nil {
		t.Fatalf("hold %s's pause lock: %v", pauseIssue, err)
	}
	done := make(map[claim.Role]<-chan error, len(roles))
	for _, role := range roles {
		done[role] = underWay(t, r.ctx, "the "+string(role)+"'s stop", func(ctx context.Context) error {
			return r.pauses.stopped(ctx, r.claim(role, supervise.StateSuspended), supervise.PauseStop{Pause: held.ID})
		})
	}
	testwait.Eventually(t, "both stops to wait on LEGION-208's pause lock, each holding the mark", func() bool {
		return pauseLockWaiters(t, r.pool, pauseIssue) == len(roles)
	})
	if err := holder.Rollback(r.ctx); err != nil {
		t.Fatalf("let %s's pause lock go: %v", pauseIssue, err)
	}
	for _, role := range roles {
		select {
		case err := <-done[role]:
			if err != nil {
				t.Errorf("the %s's stop: %v", role, err)
			}
		case <-time.After(testwait.Remaining(t)):
			t.Fatalf("the %s's stop never finished once the pause lock was let go", role)
		}
	}
	if t.Failed() {
		t.FailNow()
	}

	claims := make([]string, 0, len(roles))
	for _, role := range roles {
		if got := r.stops(held.ID, role); len(got) != 1 || got[0].end != store.PauseStopStopped {
			t.Fatalf("the %s's stops = %+v, want its one stop recorded stopped", role, got)
		}
		claims = append(claims, string(mustClaimToken(t, pauseIssue, role)))
	}
	if _, wrote, err := r.st.RecordPodRelease(r.ctx, store.PodRelease{Project: "legion", Issue: pauseIssue, PodUID: "pod-1",
		Generation: 1, Roles: []string{"implementer", "tester"}, Claims: claims, At: time.Now().UTC()}); err != nil || !wrote {
		t.Fatalf("record the release: wrote %t, %v", wrote, err)
	}
	mu.Lock()
	defer mu.Unlock()
	want := []workerevent.Event{
		{Kind: workerevent.Release, Issue: pauseIssue, Role: "implementer", Session: "ses-implementer", Pod: "pod-1"},
		{Kind: workerevent.Release, Issue: pauseIssue, Role: "tester", Session: "ses-tester", Pod: "pod-1"},
	}
	if !slices.Equal(events, want) {
		t.Fatalf("worker events = %+v, want the release of each stopped session %+v", events, want)
	}
}
