package daemon

import (
	"context"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func noRoleRig(t *testing.T, parked bool) (*idleRig, *outboxPublisher) {
	t.Helper()
	ctx := context.Background()
	rig := newLeftPodRig(t, parked)
	publisher := &outboxPublisher{}
	rig.runner.notices = publisher
	if _, err := rig.pool.Exec(ctx, `update claims set state = 'failed', locator = null
		where token = $1`, string(rig.token)); err != nil {
		t.Fatalf("fail the planner: %v", err)
	}
	implementer := supervise.Claim{Token: mustClaimToken(t, rig.issue.Key, claim.RoleImplementer), Project: "legion",
		Tree: rig.issue.Tree, Issue: rig.issue.Key, Role: claim.RoleImplementer, TreeEpoch: 1, Generation: 1,
		ServingGeneration: 1, State: supervise.StateQueued,
		Session: "ses-implementer", SessionFile: "/tmp/implementer.jsonl", PluginContract: api.DaemonAPIVersion()}
	if _, err := rig.st.PutClaim(ctx, implementer); err != nil {
		t.Fatalf("seed the child's suspended implementer: %v", err)
	}
	quietPod(t, rig)
	if _, _, err := createPinnedForTest(t, rig.sup, ctx, supervise.Claim{Token: mustClaimToken(t, rig.issue.Tree, claim.RoleArchitect),
		Project: "legion", Tree: rig.issue.Tree, Issue: rig.issue.Tree, Role: claim.RoleArchitect,
		State: supervise.StateWorking}, ""); err != nil {
		t.Fatalf("create the root's architect: %v", err)
	}
	return rig, publisher
}

func TestAnUnownedReleaseRefusesAStartOrTurnAfterTheSweep(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, write string }{
		{"a start", `update claims c set last_start_row = r.started_row + 1
			from issue_releases r where r.issue = c.issue and c.token = $1`},
		{"a turn", `update claims set last_turn_start = clock_timestamp() where token = $1`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig, _ := noRoleRig(t, false)
			rig.rt.ScriptIssuePod(rig.issue.Key, "pod-a")
			rig.w.releaseUnownedPods(t.Context())
			if !rig.marked(t) {
				t.Fatal("the sweep did not mark the release")
			}
			rig.rt.beforeAuthorize = func() {
				if _, err := rig.pool.Exec(t.Context(), tc.write, string(rig.token)); err != nil {
					t.Errorf("record %s before teardown authorization: %v", tc.name, err)
				}
			}
			rig.drain(t)
			requireRefusedTeardown(t, rig, "ReleaseIssue")
			if rig.marked(t) || len(rig.records(t).Releases) != 0 || len(holdsOf(t, rig, workflow.IdleHoldOvertaken)) != 1 {
				t.Fatalf("after cancellation: marked = %t, records = %+v; want no release and one overtaken hold", rig.marked(t), rig.records(t))
			}
		})
	}
}

func TestALeftPodSuspensionWithNoRoleHonorsItsTurnFence(t *testing.T) {
	t.Parallel()
	for _, laterTurn := range []bool{false, true} {
		name := "no newer turn"
		if laterTurn {
			name = "newer turn before authorization"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig, _ := noRoleRig(t, true)
			rig.rt.ScriptIssuePod(rig.issue.Key, "pod-a")
			if rows := rig.queuedBy(t, func() { idlePasses(rig) }); !slices.Equal(rows, []string{"issue_suspend"}) {
				t.Fatalf("the sweep queued %v, want one suspension and no role stops", rows)
			}
			if laterTurn {
				rig.rt.beforeAuthorize = func() {
					if _, err := rig.pool.Exec(t.Context(), `update claims set last_turn_start = clock_timestamp() where token = $1`, string(rig.token)); err != nil {
						t.Errorf("record a turn before suspension authorization: %v", err)
					}
				}
			}
			rig.drain(t)
			if laterTurn {
				requireRefusedTeardown(t, rig, "SuspendIssue")
			} else if asked := rig.rt.teardownsAsked(); !slices.Equal(asked, []string{"SuspendIssue"}) || rig.rt.authorizedTeardowns() != 1 {
				t.Fatalf("teardowns asked = %v, authorized = %d; want one authorized suspension", asked, rig.rt.authorizedTeardowns())
			}
			if planner := rig.storedClaim(t, rig.token); planner.State != supervise.StateFailed || planner.Locator != nil {
				t.Fatalf("the planner has state %s and locator %+v, want failed with no process", planner.State, planner.Locator)
			}
			if rows := rig.rows(t); len(rows) != 0 {
				t.Fatalf("rows after the suspension = %v, want none", rows)
			}
		})
	}
}

type commitWatch struct {
	outboxTrees
	commits atomic.Int32
}

func (s *commitWatch) CommitIssueRelease(ctx context.Context, project string, release store.IssueReleased,
	outOfWorkflow func(status string) bool) (store.ReleaseDecision, error) {
	decision, err := s.outboxTrees.CommitIssueRelease(ctx, project, release, outOfWorkflow)
	if err == nil && decision.Committed {
		s.commits.Add(1)
	}
	return decision, err
}

func TestAQueuedTeardownDoesNotTakeThePodThatReplacedItsTarget(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, kind, method  string
		parked, beforeDrain bool
	}{
		{name: "unowned release before the lane runs", kind: "issue_release", method: "ReleaseIssue", beforeDrain: true},
		{name: "unowned release before runtime authorization", kind: "issue_release", method: "ReleaseIssue"},
		{name: "left pod close before runtime authorization", kind: "issue_suspend", method: "SuspendIssue", parked: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig, _ := noRoleRig(t, tc.parked)
			var logs syncBuffer
			rig.runner.log = jsonLogger(&logs)
			watch := &commitWatch{outboxTrees: rig.st}
			rig.runner.trees = watch
			rig.rt.ScriptIssuePod(rig.issue.Key, "pod-a")
			if rows := rig.queuedBy(t, func() { idlePasses(rig) }); !slices.Equal(rows, []string{tc.kind}) {
				t.Fatalf("the sweep queued %v, want one %s", rows, tc.kind)
			}
			var target string
			if err := rig.pool.QueryRow(t.Context(), `select payload->>'podUid' from outbox where issue = $1 and kind = $2`,
				rig.issue.Key, tc.kind).Scan(&target); err != nil || target != "pod-a" {
				t.Fatalf("the queued teardown names pod %q (%v), want pod-a", target, err)
			}
			replace := func() { rig.rt.ScriptIssuePod(rig.issue.Key, "pod-b") }
			if tc.beforeDrain {
				replace()
			} else {
				rig.rt.beforeAuthorize = replace
			}
			rig.drain(t)
			requireRefusedTeardown(t, rig, tc.method)
			if pod, present := rig.rt.IssuePod(rig.issue.Key); !present || pod != "pod-b" {
				t.Fatalf("runtime pod = %q (present %t), want pod-b left standing", pod, present)
			}
			if rows := rig.rows(t); len(rows) != 0 || rig.marked(t) || len(rig.records(t).Releases) != 0 {
				t.Fatalf("rows = %v, marked = %t, releases = %+v; want teardown finished without a release", rows, rig.marked(t), rig.records(t).Releases)
			}
			if commits := watch.commits.Load(); commits != 0 {
				t.Fatalf("committed releases = %d, want none", commits)
			}
			if failed := loggedMessages(t, logs.String(), "outbox row failed"); len(failed) != 0 {
				t.Fatalf("the stale teardown failed rather than finishing: %v", failed)
			}
			if !tc.parked {
				if holds := rig.records(t).Holds; len(holds) != 1 || holds[0].Reason != workflow.IdleHoldOvertaken.String() {
					t.Fatalf("holds = %+v, want one %s", holds, workflow.IdleHoldOvertaken)
				}
				if lines := loggedMessages(t, logs.String(), idleRigReleaseTargetGone); len(lines) != 1 || lines[0]["pod"] != "pod-a" {
					t.Fatalf("the teardown logged %v, want the one cancellation naming pod-a", lines)
				}
			}
		})
	}
}

func requireRefusedTeardown(t *testing.T, rig *idleRig, method string) {
	t.Helper()
	asked, refused, authorized := rig.rt.teardownsAsked(), rig.rt.refusals(), rig.rt.authorizedTeardowns()
	if !slices.Equal(asked, []string{method}) || refused != 1 || authorized != 0 {
		t.Fatalf("teardowns asked = %v, refused = %d, authorized = %d; want one refused %s", asked, refused, authorized, method)
	}
}
