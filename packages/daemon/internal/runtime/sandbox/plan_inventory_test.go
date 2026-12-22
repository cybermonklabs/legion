package sandbox

import (
	"context"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// inventoryStore keeps the rig's claim/lifecycle stand-ins but reads the slot inventory through
// production SQL. No precomputed map can conceal a difference from the workflow's placement rule.
type inventoryStore struct {
	Store
	plans *store.Store
}

func (s inventoryStore) PlanAgents(ctx context.Context, project, issue string) (map[claim.Agent]claim.Role, error) {
	return s.plans.PlanAgents(ctx, project, issue)
}

// An existing implementer claim builds a pod with the prober's own slot before that claim starts.
// Adding the same plan to an older pod detects that slot as drift. Both paths read real named
// steps and role definitions; a shared stored key is not a shared effective claim slot.
func TestTheProductionPlanInventoryBuildsAndDriftsTheOtherRoleOfASharedKey(t *testing.T) {
	t.Parallel()
	for _, addedLater := range []bool{false, true} {
		name := "the existing claim builds all effective slots"
		if addedLater {
			name = "the older pod lacks the newly planned slot"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			st := keptPodStore(t)
			records := record.NewStore()
			planned := func(ctx context.Context, issue string, role claim.Role) (appauth.Planned, error) {
				var found appauth.Planned
				err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
					row, ok, err := records.PlanRoleOf(ctx, tx, issue, string(role))
					found = appauth.Planned{Defines: ok, Type: row.Type}
					return err
				})
				return found, err
			}
			g := newRig(t, nil, withProjectTokensOf(refusingOwnerTokens{refuse: new(atomic.Bool)}, planned))
			g.r.store = inventoryStore{Store: g.r.store, plans: st}
			var before runtime.Locator
			if addedLater {
				before = g.spawn(testSpec(t, deploymentImplementer, claim.RoleImplementer, testTree))
			}
			steps := record.NameAgents(nil, nil, nil, []record.PlanStep{
				{Issue: testTree, Generation: 1, Task: "a", Position: 1, Role: "implementer", Type: plan.TypeImplementation, AgentKey: "a"},
				{Issue: testTree, Generation: 1, Task: "a", Position: 2, Role: "prober", Type: plan.TypeTesting, AgentKey: "a"},
			})
			if err := store.Transact(g.ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				if err := records.PutPlan(ctx, tx, record.PlanVersion{Issue: testTree, Generation: 1, Version: 1,
					ArtifactID: "plan-artifact", Source: record.PlanSourceOwner, GivenBy: "legion-legion-legion-208-architect", GivenAt: rigNow},
					[]record.PlanTask{{Issue: testTree, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Build and probe.", State: record.TaskWaiting}}, steps); err != nil {
					return err
				}
				return records.PutPlanRoles(ctx, tx, testTree, 1, 1, []record.PlanRole{{Issue: testTree, Generation: 1, Role: "prober",
					PlanVersion: 1, Type: plan.TypeTesting, Prompt: "Probe."}})
			}); err != nil {
				t.Fatal(err)
			}
			if addedLater {
				drift, err := g.r.PodSlotsDrift(g.ctx, testTree, before.Sandbox.PodUID)
				if err != nil || !slices.ContainsFunc(drift, func(reason runtime.DriftReason) bool {
					return reason.Kind == runtime.DriftRoles && strings.Contains(reason.Text, "prober")
				}) {
					t.Fatalf("the older pod's slot drift = %+v, %v, want missing prober", drift, err)
				}
				return
			}
			loc := g.spawn(testSpec(t, deploymentImplementer, claim.RoleImplementer, testTree))
			want := append(slices.Clone(claim.Roles), claim.Role("prober"))
			if got := builtRoles(g.pod(loc.Sandbox.Name).Spec); !slices.Equal(got, want) {
				t.Fatalf("the pod built by the implementer has slots %v, want %v", got, want)
			}
			secret := g.secret(roleSecretName(loc.Sandbox.Name, "prober"))
			if secret == nil {
				t.Fatal("the pod has no prober Secret")
			}
			owner := string(secret.Data[GitHubDefaultKey])
			// The rig's leases are refusingOwnerTokens': a role of the type testing acts as the review App.
			if token, err := ghconfig.TokenFromHosts(secret.Data[GitHubHostsKey(owner)]); err != nil || token != "ghs_"+string(appauth.Review)+"_"+strings.ToLower(owner)+"_write" {
				t.Fatalf("the prober's credential = %q, %v, want the review App's write lease on %s", token, err, owner)
			}
			var prober claim.Token
			if err := store.Transact(g.ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				stored, err := records.Plan(ctx, tx, testTree, 1)
				if err != nil {
					return err
				}
				prober, err = record.StepRunClaim(testProject, testTree, "prober", stored.Steps["a"][1], true)
				return err
			}); err != nil || prober != "legion-legion-legion-208-prober" {
				t.Fatalf("StepRunClaim = %s, %v, want the prober's own claim", prober, err)
			}
			if _, lack := g.r.PodLacks(testTree, "prober", "prober"); lack.Any() {
				t.Fatalf("the actual prober start would wait for its slot: %+v", lack)
			}
			spec := testSpec(t, prober, "prober", testTree)
			spec.PlanRole = true
			if started := g.spawn(spec); started.Sandbox.PodUID != loc.Sandbox.PodUID {
				t.Fatalf("the prober started in pod %s, want the existing pod %s", started.Sandbox.PodUID, loc.Sandbox.PodUID)
			}
			if drift, err := g.r.PodSlotsDrift(g.ctx, testTree, loc.Sandbox.PodUID); err != nil || len(drift) != 0 {
				t.Fatalf("the complete pod's slot drift = %+v, %v, want none", drift, err)
			}
		})
	}
}

func TestAnIssuePodCanStartACheckerWithoutReplacingTheImplementersPod(t *testing.T) {
	t.Parallel()
	st := keptPodStore(t)
	g := newRig(t, nil, withOptions(func(o *Options) {
		o.ProductionCheckRole = claim.RoleTester
		o.Store = inventoryStore{Store: o.Store, plans: st}
	}))
	if err := store.Transact(g.ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutPlan(ctx, tx, record.PlanVersion{Issue: testTree, Generation: 1, Version: 1,
			ArtifactID: "plan-artifact", Source: record.PlanSourceOwner, GivenBy: "legion-legion-legion-208-architect", GivenAt: rigNow},
			[]record.PlanTask{
				{Issue: testTree, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Make A.", State: record.TaskWaiting},
				{Issue: testTree, Generation: 1, Task: "b", PlanVersion: 1, BlockText: "Make B.", State: record.TaskWaiting},
			}, []record.PlanStep{
				{Issue: testTree, Generation: 1, Task: "a", Position: 1, Role: "implementer", Type: plan.TypeImplementation, Agent: "implementer"},
				{Issue: testTree, Generation: 1, Task: "b", Position: 1, Role: "implementer", Type: plan.TypeImplementation, Agent: "implementer-2"},
			})
	}); err != nil {
		t.Fatal(err)
	}
	impl := g.spawn(testSpec(t, deploymentImplementer, claim.RoleImplementer, testTree))
	const slot claim.Agent = "chk-1-1"
	if _, lack := g.r.PodLacks(testTree, slot, claim.RoleTester); lack.Any() {
		t.Fatalf("the running implementer's pod lacks the production checker's slot: %+v", lack)
	}
	token, err := claim.AgentToken(testProject, testTree, slot)
	if err != nil {
		t.Fatal(err)
	}
	checker := g.spawn(testSpec(t, token, claim.RoleTester, testTree))
	if checker.Sandbox.PodUID != impl.Sandbox.PodUID {
		t.Fatalf("the checker started in pod %s, want the existing pod %s", checker.Sandbox.PodUID, impl.Sandbox.PodUID)
	}
}
