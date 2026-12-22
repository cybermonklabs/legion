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

// A step of another role uses the same slot even in a pod that existed before the plan.
// Its launch must still install the new role's App in that slot.
func TestTheProductionPlanInventoryReusesTheSlotOfASharedKey(t *testing.T) {
	t.Parallel()
	for _, addedLater := range []bool{false, true} {
		name := "the plan is present at the first launch"
		if addedLater {
			name = "the plan is registered in an existing pod"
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
			loc := before
			if !addedLater {
				loc = g.spawn(testSpec(t, deploymentImplementer, claim.RoleImplementer, testTree))
			}
			if got := builtRoles(g.pod(loc.Sandbox.Name).Spec); !slices.Equal(got, claim.Roles) {
				t.Fatalf("the pod has slots %v, want only the configured slots %v", got, claim.Roles)
			}
			if drift, err := g.r.PodSlotsDrift(g.ctx, testTree, loc.Sandbox.PodUID); err != nil || len(drift) != 0 {
				t.Fatalf("the pod's slot drift = %+v, %v, want none for a second role on the same slot", drift, err)
			}
			var prober claim.Token
			if err := store.Transact(g.ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				stored, err := records.Plan(ctx, tx, testTree, 1)
				if err != nil {
					return err
				}
				prober, err = record.StepRunClaim(testProject, testTree, "prober", stored.Steps["a"][1], true)
				return err
			}); err != nil || prober != deploymentImplementer {
				t.Fatalf("StepRunClaim = %s, %v, want the key's claim %s", prober, err, deploymentImplementer)
			}
			judgedRole := runtime.JudgedRole(true, "implementer", "prober")
			if _, lack := g.r.PodLacks(testTree, "implementer", judgedRole); lack.Any() {
				t.Fatalf("the prober would wait for a new slot: %+v", lack)
			}
			spec := testSpec(t, prober, "prober", testTree)
			spec.PlanRole = true
			if started := g.resumeNext(loc, &spec); started.Sandbox.PodUID != loc.Sandbox.PodUID {
				t.Fatalf("the prober started in pod %s, want the existing pod %s", started.Sandbox.PodUID, loc.Sandbox.PodUID)
			}
			secret := g.secret(roleSecretName(loc.Sandbox.Name, "implementer"))
			owner := string(secret.Data[GitHubDefaultKey])
			if token, err := ghconfig.TokenFromHosts(secret.Data[GitHubHostsKey(owner)]); err != nil || token != "ghs_"+string(appauth.Review)+"_"+strings.ToLower(owner)+"_write" {
				t.Fatalf("the prober's slot does not hold the review App: %v", err)
			}
		})
	}
}
