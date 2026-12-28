package sandbox

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/appauth"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghconfig"
	"github.com/cybermonklabs/legion/packages/daemon/internal/plan"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
)

type inventoryStore struct {
	Store
	plans *store.Store
}

func (s inventoryStore) PlanAgents(ctx context.Context, project, issue string) (map[claim.Agent]claim.Role, error) {
	return s.plans.PlanAgents(ctx, project, issue)
}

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

func TestStoredPlanSlotCountDoesNotGrowRoleContainerMounts(t *testing.T) {
	t.Parallel()
	mounts := func(extra int) (total, credentials int) {
		st := keptPodStore(t)
		g := newRig(t, nil, withProjectTokensOf(refusingOwnerTokens{refuse: new(atomic.Bool)}, nil))
		g.r.store = inventoryStore{Store: g.r.store, plans: st}
		steps := make([]record.PlanStep, 0, extra+1)
		want := slices.Clone(claim.Roles)
		var numbered []claim.Role
		for i := 1; i <= extra+1; i++ {
			steps = append(steps, record.PlanStep{
				Issue: testTree, Generation: 1, Task: "build", Position: i,
				Role: "implementer", Type: plan.TypeImplementation, AgentKey: fmt.Sprintf("build-%d", i),
			})
			if i > 1 {
				numbered = append(numbered, claim.Role(fmt.Sprintf("implementer-%d", i)))
			}
		}
		slices.Sort(numbered)
		want = append(want, numbered...)
		if err := store.Transact(g.ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			return record.NewStore().PutPlan(ctx, tx,
				record.PlanVersion{Issue: testTree, Generation: 1, Version: 1, ArtifactID: "plan-artifact",
					Source: record.PlanSourceOwner, GivenBy: rootToken, GivenAt: rigNow},
				[]record.PlanTask{{Issue: testTree, Generation: 1, Task: "build", PlanVersion: 1,
					BlockText: "Build.", State: record.TaskWaiting}}, record.NameAgents(nil, nil, nil, steps))
		}); err != nil {
			t.Fatal(err)
		}

		loc := g.spawn(testSpec(t, deploymentImplementer, claim.RoleImplementer, testTree))
		pod := g.pod(loc.Sandbox.Name)
		if len(pod.Spec.Containers) != 1 || pod.Spec.Containers[0].Name != "roles" {
			t.Fatalf("the issue pod runs %d containers, want one named roles", len(pod.Spec.Containers))
		}
		if got := builtRoles(pod.Spec); !slices.Equal(got, want) {
			t.Fatalf("the roles container names %v, want %v", got, want)
		}
		hostBacked := make(map[string]bool)
		for _, v := range pod.Spec.Volumes {
			hostBacked[v.Name] = v.Secret != nil || v.Projected != nil
		}
		roleMounts := pod.Spec.Containers[0].VolumeMounts
		for _, m := range roleMounts {
			if hostBacked[m.Name] {
				credentials++
			}
		}
		for _, slot := range want {
			secret := g.secret(roleSecretName(loc.Sandbox.Name, slot))
			if secret == nil {
				t.Fatalf("%s has no slot Secret", slot)
			}
			owner := string(secret.Data[GitHubDefaultKey])
			if token, err := ghconfig.TokenFromHosts(secret.Data[GitHubHostsKey(owner)]); err != nil || token == "" {
				t.Fatalf("%s has no usable GitHub credential for %q: %v", slot, owner, err)
			}
		}
		return len(roleMounts), credentials
	}

	small, smallCredentials := mounts(0)
	large, largeCredentials := mounts(50)
	if smallCredentials == 0 {
		t.Fatal("the roles container mounts no Secret or projected volume")
	}
	if large != small || largeCredentials != smallCredentials {
		t.Fatalf("roles container mounts: 6 slots %d total (%d Secret/projected), 56 slots %d total (%d Secret/projected); want the same counts",
			small, smallCredentials, large, largeCredentials)
	}
	t.Logf("roles container mounts: 6 slots %d total (%d Secret/projected), 56 slots %d total (%d Secret/projected)",
		small, smallCredentials, large, largeCredentials)
}
