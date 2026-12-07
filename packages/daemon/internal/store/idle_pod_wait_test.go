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

// waitText is the last error the outbox writes for a start of role that waits for the root
// issue's pod (the outbox's roleWaitsForItsPod): the text people read, which no reader decides on.
func waitText(role claim.Role) string {
	return pods.StartWaitsForPodPrefix + string(role) + " of LEGION-208, in the pod pod-1: the pod was built before the deployment defined " + string(role)
}

// queueTriedStart queues a start row of role on the root issue with id, leases it, and returns it
// to the outbox through record.Store.RetryOutbox with lastError, as a try of the outbox leaves it
// on its backoff. awaitsPod is whether that try ended in a wait for the issue's pod, which the
// retry records in the row's awaits_pod_since: a row whose last error reads as such a wait but
// whose try did not end in one waits for nothing. The row names no claim (queueTriedStartOf).
func queueTriedStart(t *testing.T, st *Store, id int64, role claim.Role, lastError string, awaitsPod bool) {
	t.Helper()
	queueTriedStartOf(t, st, id, role, "", lastError, awaitsPod)
}

// queueTriedStartOf is queueTriedStart of a row that names claimed, the claim the start acts on
// (record.SuperviseRequest.Claim), and no claim where claimed is "", as the role's own start does.
func queueTriedStartOf(t *testing.T, st *Store, id int64, role claim.Role, claimed claim.Token, lastError string, awaitsPod bool) {
	t.Helper()
	ctx := context.Background()
	if _, err := st.Pool().Exec(ctx, `insert into outbox (id, kind, issue, payload, attempts, next_at, last_error, lease_token, lease_until)
		values ($1, 'supervise', $2, jsonb_strip_nulls(jsonb_build_object('op', 'start', 'tree', $2::text, 'role', $3::text,
			'generation', 1, 'claim', nullif($4::text, ''))), 0, now(), '', 'tried', now() + interval '1 minute')`,
		id, rootIssue, string(role), string(claimed)); err != nil {
		t.Fatal(err)
	}
	var awaitsPodAt *time.Time
	if awaitsPod {
		now := time.Now().UTC()
		awaitsPodAt = &now
	}
	if err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().RetryOutbox(ctx, tx, id, "tried", time.Now().UTC(), lastError, awaitsPodAt)
	}); err != nil {
		t.Fatal(err)
	}
}

// suspendedImplementer stores the root issue's implementer claim suspended by suspendedBy.
func suspendedImplementer(t *testing.T, st *Store, suspendedBy supervise.SuspendSource) {
	t.Helper()
	if err := st.PutClaim(context.Background(), supervise.Claim{Token: claim.Token("legion-legion-legion-208-implementer"),
		Project: "legion", Tree: rootIssue, Issue: rootIssue, Role: claim.RoleImplementer, TreeEpoch: 1, Generation: 1,
		State: supervise.StateSuspended, SuspendedBy: suspendedBy}); err != nil {
		t.Fatal(err)
	}
}

// A start that waits because the issue's pod was built before its role is no delivery the pod
// waits for: the pod cannot run it, and only its round or its release lets it start, so the idle
// rule for a pod with no live claim must not wait on it. The view names such a start's role. The
// wait is the row's awaits_pod_since alone (pods.StartWaitsForPodSQL): a start of the tester whose
// last error reads as the same wait, but whose try did not record one, waits for its delivery as
// any start does, and the view names no wait of it. The control is the readers testing the text
// again, which reads the tester's row as a wait for the pod.
func TestTheIdleViewCountsAStartThatWaitsForItsPodAsNoDelivery(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	openRunningTree(t, st)
	suspendedImplementer(t, st, supervise.SuspendedByOperator)
	queueTriedStart(t, st, 31, "checker", waitText("checker"), true)

	view := idleViewOf(t, st, rootIssue)
	if view.Waiting {
		t.Errorf("the view reads a delivery waiting, want none: the one start waits for its pod")
	}
	if !slices.Equal(view.StartsWaitingForPod, []pods.PodWait{{Role: "checker", Slot: "checker"}}) {
		t.Errorf("the view's starts waiting for the pod = %v, want [checker]", view.StartsWaitingForPod)
	}

	queueTriedStart(t, st, 32, claim.RoleTester, waitText(claim.RoleTester), false)
	view = idleViewOf(t, st, rootIssue)
	if !view.Waiting {
		t.Errorf("the view reads no delivery waiting, want the tester's start, whose try recorded no wait for the pod")
	}
	if !slices.Equal(view.StartsWaitingForPod, []pods.PodWait{{Role: "checker", Slot: "checker"}}) {
		t.Errorf("the view's starts waiting for the pod = %v, want [checker]: the tester's last error is no wait", view.StartsWaitingForPod)
	}
}

// Two agents of one role whose starts both wait for the pod are two starts of the view, each named
// by the slot (claim.Token.Slot) of the claim it acts on: the role's own agent, whose start names
// no claim and so acts on the role's own token (record.SuperviseRequest.ClaimOf), and a second
// agent, whose start names its `…-implementer-2` token. A start that names the role's own token
// acts on the claim of the start that names none, so the view lists the two as one.
//
// The control is the view reading a start's slot from its role: both agents' starts then read
// `implementer`, the view lists one start, and this test fails.
func TestTheIdleViewListsTheWaitingStartsOfTwoAgentsOfOneRoleApart(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	openRunningTree(t, st)
	suspendedImplementer(t, st, supervise.SuspendedByOperator)
	own, err := claim.NewToken("legion", rootIssue, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	second, err := claim.AgentToken("legion", rootIssue, "implementer-2")
	if err != nil {
		t.Fatal(err)
	}
	queueTriedStartOf(t, st, 41, claim.RoleImplementer, "", waitText(claim.RoleImplementer), true)
	queueTriedStartOf(t, st, 42, claim.RoleImplementer, second, waitText(claim.RoleImplementer), true)
	queueTriedStartOf(t, st, 43, claim.RoleImplementer, own, waitText(claim.RoleImplementer), true)

	want := []pods.PodWait{{Role: claim.RoleImplementer, Slot: "implementer"}, {Role: claim.RoleImplementer, Slot: "implementer-2"}}
	if got := idleViewOf(t, st, rootIssue).StartsWaitingForPod; !slices.Equal(got, want) {
		t.Errorf("the view's starts waiting for the pod = %v, want %v: the role's own agent and its second agent apart", got, want)
	}
}

// The release reads the same set at its boundary as the rule that holds a pod: a start that
// waits for the pod, queued before the mark, does not overtake the release, where any other start
// queued before it does, one whose last error reads as the wait but whose try recorded none among
// them.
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
