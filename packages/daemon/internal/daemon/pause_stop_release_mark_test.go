package daemon

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workerevent"
)

func TestTwoStopsOfOnePodWhileItsReleaseMarkStandsBothLand(t *testing.T) {
	t.Parallel()
	const pod = "pod-1"
	roles := []claim.Role{claim.RoleImplementer, claim.RoleTester}
	r := newPauseRig(t)
	for _, role := range roles {
		live := r.claim(role, supervise.StateIdle)
		live.Locator = podUpdateLocator(live.Token, pauseIssue, pod)
		if _, err := r.st.PutClaim(r.ctx, live); err != nil {
			t.Fatalf("seed the %s's live claim in %s: %v", role, pod, err)
		}
	}
	if _, err := r.pool.Exec(r.ctx, `insert into issue_releases
		(project, issue, generation, first_row, boundary_row, last_row, started_row, role, marked_at, kind)
		values ('legion', $1, 1, 18, 20, 22, 0, $2, now(), 'unowned')`, pauseIssue, string(claim.RoleImplementer)); err != nil {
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
	held := r.pauseLegion()
	sup, rt := r.supervisor()
	sup.store, sup.deps.Store = r.st, r.st
	runner := &outbox{pool: r.pool, records: record.NewStore(), supervisor: sup, trees: r.st, project: "legion",
		dispatchProject: "LEGION", log: quietLogger(), now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	rows := make(map[claim.Role]record.OutboxRow, len(roles))
	for _, role := range roles {
		row := record.OutboxRow{Kind: record.OutboxKindSupervise}
		if err := r.pool.QueryRow(r.ctx, `select id, issue, payload from outbox where kind = 'supervise'
			and payload->>'op' = 'pause_stop' and payload->>'role' = $1`, string(role)).Scan(&row.ID, &row.Issue, &row.Payload); err != nil {
			t.Fatalf("read the pause's stop row of the %s: %v", role, err)
		}
		rows[role] = row
	}

	holder, err := r.pool.BeginTx(r.ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(r.ctx) }()
	if err := store.LockIssueForPause(r.ctx, holder, pauseIssue); err != nil {
		t.Fatalf("hold %s's pause lock: %v", pauseIssue, err)
	}
	var mark int64
	if err := holder.QueryRow(r.ctx, `select id from issue_releases where project = 'legion' and issue = $1 for share`,
		pauseIssue).Scan(&mark); err != nil {
		t.Fatalf("hold %s's release mark for share: %v", pauseIssue, err)
	}
	done := make(map[claim.Role]chan error, len(roles))
	for _, role := range roles {
		ran := make(chan error, 1)
		done[role] = ran
		row := rows[role]
		go func() { ran <- runner.execute(r.ctx, row) }()
	}
	for _, role := range roles {
		select {
		case err := <-done[role]:
			if err != nil {
				t.Errorf("the %s's stop: %v", role, err)
			}
		case <-time.After(testwait.Remaining(t)):
			t.Fatalf("the %s's stop never finished while another transaction held %s's pause lock and its release mark %d for share", role, pauseIssue, mark)
		}
	}
	if t.Failed() {
		t.FailNow()
	}
	if err := holder.Rollback(r.ctx); err != nil {
		t.Fatalf("let %s's pause lock and release mark go: %v", pauseIssue, err)
	}

	for _, role := range roles {
		token := mustClaimToken(t, pauseIssue, role)
		session := "ses-" + string(role)
		if got := r.stops(held.ID, role); len(got) != 1 || got[0].end != store.PauseStopStopped {
			t.Fatalf("the %s's stops = %+v, want its one stop recorded stopped", role, got)
		}
		machine, ok := sup.Machine(token)
		if !ok {
			t.Fatalf("the supervisor holds no machine of the %s after its stop", role)
		}
		if c := machine.Claim(); c.State != supervise.StateQueued || c.Session != session || c.Locator != nil {
			t.Fatalf("the %s after its stop is %s on %q with process %+v, want queued, its session kept, no process", role, c.State, c.Session, c.Locator)
		}
		stored, found, err := r.st.ClaimOfProject(r.ctx, "legion", token)
		if err != nil || !found || stored.State != supervise.StateQueued || stored.Session != session || stored.Locator != nil {
			t.Fatalf("the stored %s after its stop = found %t, %s on %q with process %+v, %v; want queued, its session kept, no process",
				role, found, stored.State, stored.Session, stored.Locator, err)
		}
	}
	if got := len(rt.CallsOf("Stop")); got != len(roles) {
		t.Fatalf("the runtime was asked to stop %d processes, want the one of each role in %s", got, pod)
	}
	want := []workerevent.Event{
		{Kind: workerevent.End, Issue: pauseIssue, Role: "implementer", Session: "ses-implementer"},
		{Kind: workerevent.End, Issue: pauseIssue, Role: "tester", Session: "ses-tester"},
	}
	byRole := func(a, b workerevent.Event) int { return strings.Compare(a.Role, b.Role) }
	mu.Lock()
	ended := slices.SortedFunc(slices.Values(events), byRole)
	mu.Unlock()
	if !slices.Equal(ended, want) {
		t.Fatalf("worker events after the stops = %+v, want the end of each stopped session %+v", ended, want)
	}

	if _, wrote, err := r.st.RecordPodRelease(r.ctx, store.PodRelease{Project: "legion", Issue: pauseIssue,
		Generation: 1, At: time.Now().UTC()}); err != nil || !wrote {
		t.Fatalf("record the release of %s: wrote %t, %v", pod, wrote, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if got := slices.SortedFunc(slices.Values(events), byRole); !slices.Equal(got, want) {
		t.Fatalf("worker events after the release's record = %+v, want the stops' %+v alone: each session's end was told at its stop", got, want)
	}
}
