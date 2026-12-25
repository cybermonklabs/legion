package store

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func waitText(role claim.Role) string {
	return pods.StartWaitsForPodPrefix + string(role) + " of LEGION-208, in the pod pod-1: the pod was built before the issue's plan named " + string(role)
}

func queueTriedStart(t *testing.T, st *Store, id int64, role claim.Role, lastError string, awaitsPod bool) {
	t.Helper()
	queueTriedStartNaming(t, st, id, role, "", lastError, awaitsPod)
}

func queueTriedStartNaming(t *testing.T, st *Store, id int64, role claim.Role, named claim.Token, lastError string, awaitsPod bool) {
	t.Helper()
	ctx := context.Background()
	if _, err := st.Pool().Exec(ctx, `insert into outbox (id, kind, issue, payload, attempts, next_at, last_error, lease_token, lease_until)
		values ($1, 'supervise', $2, jsonb_strip_nulls(jsonb_build_object('op', 'start', 'tree', $2::text, 'role', $3::text, 'generation', 1,
			'claim', nullif($4::text, ''))), 0, now(), '',
			'tried', now() + interval '1 minute')`,
		id, rootIssue, string(role), string(named)); err != nil {
		t.Fatal(err)
	}
	var awaitsPodAt *time.Time
	if awaitsPod {
		now := time.Now().UTC()
		awaitsPodAt = &now
	}
	if err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().RetryOutbox(ctx, tx, id, "tried", record.OutboxRetry{NextAt: time.Now().UTC(), LastError: lastError, AwaitsPodAt: awaitsPodAt})
	}); err != nil {
		t.Fatal(err)
	}
}

func suspendedImplementer(t *testing.T, st *Store, suspendedBy supervise.SuspendSource) {
	t.Helper()
	if err := st.PutClaim(context.Background(), supervise.Claim{Token: claim.Token("legion-legion-legion-208-implementer"),
		Project: "legion", Tree: rootIssue, Issue: rootIssue, Role: claim.RoleImplementer, TreeEpoch: 1, Generation: 1,
		State: supervise.StateSuspended, SuspendedBy: suspendedBy}); err != nil {
		t.Fatal(err)
	}
}

func TestTheIdleViewCountsAStartThatWaitsForItsPodAsNoDelivery(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := context.Background()
	openRunningTree(t, st)
	suspendedImplementer(t, st, supervise.SuspendedByOperator)
	queueTriedStart(t, st, 31, "checker", waitText("checker"), true)

	view := idleViewOf(t, st, rootIssue)
	if view.Waiting {
		t.Errorf("the view reads a delivery waiting, want none: the one start waits for its pod")
	}
	if want := []pods.PodWaitingStart{{Role: "checker", Slot: "checker"}}; !slices.Equal(view.WaitingStarts, want) {
		t.Errorf("the view's starts waiting for the pod = %+v, want %+v", view.WaitingStarts, want)
	}
	if view.HeldFor != "" {
		t.Errorf("the view's hold = %q, want none", view.HeldFor)
	}

	queueTriedStart(t, st, 32, claim.RoleTester, waitText(claim.RoleTester), false)
	view = idleViewOf(t, st, rootIssue)
	if !view.Waiting {
		t.Errorf("the view reads no delivery waiting, want the tester's start, whose try recorded no wait for the pod")
	}
	if want := []pods.PodWaitingStart{{Role: "checker", Slot: "checker"}}; !slices.Equal(view.WaitingStarts, want) {
		t.Errorf("the view's starts waiting for the pod = %+v, want %+v: the tester's last error is no wait", view.WaitingStarts, want)
	}

	if err := st.RecordPodHold(ctx, PodHold{Project: "legion", Issue: rootIssue, Reason: "unowned_operator_suspended", At: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	if view := idleViewOf(t, st, rootIssue); view.HeldFor != "unowned_operator_suspended" {
		t.Errorf("the view's hold = %q, want unowned_operator_suspended", view.HeldFor)
	}
}

func TestTheIdleViewReadsTheSlotOfEachStartThatWaitsForItsPod(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	openRunningTree(t, st)
	suspendedImplementer(t, st, supervise.SuspendedByOperator)
	second := claim.Token("legion-legion-legion-208-implementer-2")
	queueTriedStart(t, st, 31, "checker", waitText("checker"), true)
	queueTriedStartNaming(t, st, 32, claim.RoleImplementer, second, waitText(claim.RoleImplementer), true)
	queueTriedStartNaming(t, st, 33, claim.RoleImplementer, second, waitText(claim.RoleImplementer), true)
	queueTriedStart(t, st, 34, claim.RoleImplementer, waitText(claim.RoleImplementer), true)

	view := idleViewOf(t, st, rootIssue)
	want := []pods.PodWaitingStart{{Role: "checker", Slot: "checker"}, {Role: claim.RoleImplementer, Slot: "implementer-2"},
		{Role: claim.RoleImplementer, Slot: claim.Agent(claim.RoleImplementer)}}
	if !slices.Equal(view.WaitingStarts, want) {
		t.Errorf("the view's waiting starts = %+v, want %+v", view.WaitingStarts, want)
	}
}

func TestAReleaseIsNotOvertakenByAStartThatWaitsForItsPod(t *testing.T) {
	t.Parallel()
	const first, boundary, last = 18, 20, 22
	for _, tc := range []struct {
		name      string
		other     string
		want      ReleaseAct
		wantCause ReleaseCause
	}{
		{name: "the start waits for its pod", want: ReleaseActs},
		{name: "and another start waits on Dispatch", other: "Dispatch is down", want: ReleaseCancel, wantCause: ReleaseCauseOvertaken},
		{name: "and another start's last error reads as the wait, with none recorded", other: waitText(claim.RoleTester),
			want: ReleaseCancel, wantCause: ReleaseCauseOvertaken},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := migratedStore(t)
			ctx := context.Background()
			openRunningTree(t, st)
			suspendedImplementer(t, st, supervise.SuspendedByReleased)
			queueTriedStart(t, st, first-2, "checker", waitText("checker"), true)
			if tc.other != "" {
				queueTriedStart(t, st, first-1, claim.RoleTester, tc.other, false)
			}
			markRelease(t, st, first, boundary, last, 0, claim.RoleImplementer)
			decision, err := st.IssueReleaseStop(ctx, "legion", rootIssue, boundary)
			if err != nil {
				t.Fatal(err)
			}
			if decision.Act != tc.want || decision.Cause != tc.wantCause {
				t.Errorf("the boundary = %s for %s, want %s for %s", decision.Act, decision.Cause, tc.want, tc.wantCause)
			}
		})
	}
}
