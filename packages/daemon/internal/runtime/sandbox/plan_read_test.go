package sandbox

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/appauth"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

var errPlanUnread = errors.New("the database is not answering")

func TestALaunchWhosePlanCannotBeReadBuildsTheSlotsOfItsRolesAndItsOwn(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		token claim.Token
		want  []claim.Role
	}{
		{name: "a claim named for its role", token: deploymentImplementer, want: claim.Roles},
		{name: "an agent whose name is no role", token: secondImplementer, want: append(slices.Clone(claim.Roles), "implementer-2")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newRig(t, nil, withPlanAgents(map[claim.Agent]claim.Role{
				"implementer": claim.RoleImplementer, "reviewer": claim.RoleReviewer, "implementer-2": claim.RoleImplementer, "tester-2": claim.RoleTester,
			}))
			g.store.failPlan(errPlanUnread)
			loc := g.spawn(testSpec(t, tc.token, claim.RoleImplementer, testTree))
			pod := g.pod(loc.Sandbox.Name)
			if pod == nil {
				t.Fatalf("the launch built no pod %s", loc.Sandbox.Name)
			}
			if got := builtRoles(pod.Spec); !slices.Equal(got, tc.want) {
				t.Errorf("the pod's slots with the plan unread = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestALaunchWhoseClaimsCannotBeReadKeepsTheSlotsOfItsPlan(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withPlanAgents(map[claim.Agent]claim.Role{
		"implementer": claim.RoleImplementer, "implementer-2": claim.RoleImplementer, "tester-2": claim.RoleTester,
	}))
	g.store.mu.Lock()
	g.store.claims = append(g.store.claims, supervise.Claim{Token: claim.Token("legion-legion-legion-208-reviewer-2"), Project: testProject,
		Tree: testTree, Issue: testTree, Role: claim.RoleReviewer, State: supervise.StateLaunching, Generation: 2})
	g.store.mu.Unlock()
	g.store.failIssueClaims(errPlanUnread)
	loc := g.spawn(testSpec(t, rootToken, claim.RoleArchitect, testTree))
	pod := g.pod(loc.Sandbox.Name)
	if pod == nil {
		t.Fatalf("the launch built no pod %s", loc.Sandbox.Name)
	}
	if got, want := builtRoles(pod.Spec), append(slices.Clone(claim.Roles), "implementer-2", "tester-2"); !slices.Equal(got, want) {
		t.Errorf("the pod's slots with the claims unread = %v, want %v: the plan's agents' slots, and none of the claim the plan does not name", got, want)
	}
}

func TestAPodsDriftReadsNothingOfItsPlan(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withPlanAgents(map[claim.Agent]claim.Role{"implementer-2": claim.RoleImplementer}))
	loc := g.spawn(testSpec(t, deploymentImplementer, claim.RoleImplementer, testTree))
	g.store.failPlan(errPlanUnread)
	before := g.store.planReadCount()
	if drifted := driftOf(t, g, g.r, loc); len(drifted) > 0 {
		t.Errorf("PodDrift of a pod built from the configuration now, the plan unread = %q, want nothing", drifted)
	}
	if reads := g.store.planReadCount() - before; reads != 0 {
		t.Errorf("PodDrift read the issue's plan %d times, want none", reads)
	}
}

func TestAPodsPlanSlotsAreOneReadOfItsPlan(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withPlanAgents(map[claim.Agent]claim.Role{"implementer-2": claim.RoleImplementer}))
	loc := g.spawn(testSpec(t, deploymentImplementer, claim.RoleImplementer, testTree))
	before := g.store.planReadCount()
	if drifted := slotsDriftOf(t, g.ctx, g.r, testTree, loc.Sandbox.PodUID); len(drifted) > 0 {
		t.Errorf("PodSlotsDrift of a pod built with the slots of its plan = %q, want nothing", drifted)
	}
	if reads := g.store.planReadCount() - before; reads != 1 {
		t.Errorf("PodSlotsDrift read the issue's plan %d times, want once", reads)
	}
	g.store.failPlan(errPlanUnread)
	if drifted, err := g.r.PodSlotsDrift(g.ctx, testTree, loc.Sandbox.PodUID); !errors.Is(err, errPlanUnread) || len(drifted) > 0 {
		t.Errorf("PodSlotsDrift with the plan unread = %q, %v; want the read's error", drifted, err)
	}
}

func TestASlotInventoryBoundsItsRoleReadsAndCachesEachRole(t *testing.T) {
	t.Parallel()
	asked := map[claim.Role]int{}
	var contexts []context.Context
	g := newRig(t, nil, withPlanAgents(map[claim.Agent]claim.Role{
		"coder-2": "coder", "coder-3": "coder", "ghost-2": "ghost",
	}), withOptions(func(o *Options) {
		o.RoleApps.Plan = func(ctx context.Context, issue string, role claim.Role) (appauth.Planned, error) {
			if _, bounded := ctx.Deadline(); !bounded {
				t.Error("the slot's database-backed App read has no deadline")
			}
			asked[role]++
			contexts = append(contexts, ctx)
			return planOfTheRigsIssue(ctx, issue, role)
		}
	}))
	token, err := claim.AgentToken(testProject, testTree, "prober-2")
	if err != nil {
		t.Fatal(err)
	}
	l := launch{kind: issuePod{}, spec: testSpec(t, token, "prober", testTree), roles: slices.Clone(claim.Roles)}
	g.r.issueSlots(g.ctx, &l)
	if asked["coder"] != 1 || asked["ghost"] != 1 || asked["prober"] != 1 || len(asked) != 3 {
		t.Fatalf("App reads by role = %v, want one per distinct role including the launching slot", asked)
	}
	want := append(slices.Clone(claim.Roles), "coder-2", "coder-3", "prober-2")
	if !slices.Equal(l.roles, want) {
		t.Fatalf("the slot order = %v, want %v", l.roles, want)
	}
	for _, ctx := range contexts {
		if !errors.Is(ctx.Err(), context.Canceled) {
			t.Fatalf("the slot read kept its bound after returning: %v", ctx.Err())
		}
	}
}
