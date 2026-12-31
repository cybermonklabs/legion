package daemon

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

func noRoleRig(t *testing.T) *idleRig {
	t.Helper()
	ctx := context.Background()
	rig := newLeftPodRig(t, true)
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
		State: supervise.StateWorking}); err != nil {
		t.Fatalf("create the root's architect: %v", err)
	}
	return rig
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
			rig := noRoleRig(t)
			rig.rt.ScriptIssuePod(rig.issue.Key, "pod-a")
			if rows := rig.queuedBy(t, func() { idlePasses(rig) }); !slices.Equal(rows, []string{"issue_suspend"}) {
				t.Fatalf("the sweep queued %v, want one suspension and no role stops", rows)
			}
			requireLeftCloseFence(t, rig, "issue_suspend", "", "pod-a", time.Time{})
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

func TestALeftPodSuspensionRefusesToTakeAReplacementPod(t *testing.T) {
	t.Parallel()
	rig := noRoleRig(t)
	const original, replacement = "pod-a", "pod-b"
	rig.rt.ScriptIssuePod(rig.issue.Key, original)
	if queued := rig.queuedBy(t, func() { idlePasses(rig) }); !slices.Equal(queued, []string{"issue_suspend"}) {
		t.Fatalf("the sweep queued %v, want just the suspension of %s", queued, original)
	}
	requireLeftCloseFence(t, rig, "issue_suspend", "", original, time.Time{})
	rig.rt.beforeAuthorize = func() { rig.rt.ScriptIssuePod(rig.issue.Key, replacement) }
	rig.drain(t)
	requireRefusedTeardown(t, rig, "SuspendIssue")
	if live, known := rig.rt.IssuePod(rig.issue.Key); !known || live != replacement {
		t.Fatalf("the current pod is %q (known: %t), want %q left standing", live, known, replacement)
	}
	if rows := rig.rows(t); len(rows) != 0 {
		t.Fatalf("the obsolete suspension left rows %v, want none", rows)
	}
}

func requireRefusedTeardown(t *testing.T, rig *idleRig, method string) {
	t.Helper()
	asked, refused, authorized := rig.rt.teardownsAsked(), rig.rt.refusals(), rig.rt.authorizedTeardowns()
	if !slices.Equal(asked, []string{method}) || refused != 1 || authorized != 0 {
		t.Fatalf("teardowns asked = %v, refused = %d, authorized = %d; want one refused %s", asked, refused, authorized, method)
	}
}
