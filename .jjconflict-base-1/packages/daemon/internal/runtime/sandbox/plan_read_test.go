package sandbox

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
)

// errPlanUnread is a store that cannot read an issue's plan, as during a short database outage.
var errPlanUnread = errors.New("the database is not answering")

// A launch whose issue's plan cannot be read builds its pod as the stored claims' failed read
// builds its gh bundles: the slots of the runtime's roles, and the slot of its own claim where
// that is a name no role has and its launch's role names an App. It fails nothing, so no outage of
// the store is charged to the claim's launch budget. The pod then lacks any other slot the plan
// names until its update round adds it once the plan reads again (slotsDrift). The fault: the launch failed for the
// plan's read alone.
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

// The drift of a claim's pod reads nothing of the issue's plan: the sweep asks it of every claim of
// the deployment at every tick, and the slots the plan names are one question of the pod
// (PodSlotsDrift), which the sweep asks once for each issue. So a store that cannot read the plan
// leaves every other reason of the pod readable and the pod's absence still known. The fault: each
// claim's PodDrift read the plan, and failed with it, so the sweep read the pod as unread and held
// every round of the deployment for the outage.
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

// The slots of a pod's plan are one read of that plan for each question (PodSlotsDrift), and a
// plan that cannot be read is the error it answers: the sweep that asks it once for the issue's pod
// reads the pod as unread on that error (the daemon's groupDrift), so it neither opens nor ends a
// round for the outage.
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

// Inventory, per-role App checks and the fallback own-slot check share this operation's bound.
// Two numbered agents of one role read that role once, without changing sorted slot order.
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
