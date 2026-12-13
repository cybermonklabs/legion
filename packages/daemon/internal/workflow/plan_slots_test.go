package workflow

import (
	"fmt"
	"maps"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// A lasting key reserves the role's first name. The next key gets a numbered claim,
// whose real slot must pass the runtime's collision checks before the version writes anything.
func TestALaterPlansAssignedSlotsAreCheckedBeforeAnythingIsWritten(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, role, volume, planDirectory, deployedDirectory string
	}{
		{name: "a numbered plan role's gh volume", role: "prober", volume: "gh-prober-2"},
		{name: "a numbered plan role's secrets volume", role: "prober", volume: "agent-secrets-key-prober-2"},
		{name: "a numbered plan role beside a plan role's file", role: "prober", planDirectory: "prober-2-gh"},
		{name: "a numbered plan role beside a deployment role's file", role: "prober", deployedDirectory: "prober-2-gh"},
		{name: "a numbered Legion role beside a plan role's file", role: "reviewer", planDirectory: "reviewer-2-gh"},
	} {
		for _, collides := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/collides=%t", tc.name, collides), func(t *testing.T) {
				t.Parallel()
				pool := migratedPool(t)
				engine := returnEngine()
				// The twin runs the same names under the other runtime: tmux has no pod
				// volumes, and Kubernetes keeps no GitHub directory beside claim files.
				if tc.volume != "" && collides {
					engine.cfg.Deployment.PodVolumes = []string{tc.volume}
				}
				engine.cfg.Deployment.GHDirBesideFiles = collides
				if tc.volume != "" {
					engine.cfg.Deployment.GHDirBesideFiles = !collides
				}
				if tc.deployedDirectory != "" {
					engine.cfg.Deployment.Roles[tc.deployedDirectory] = plan.RoleDef{Name: tc.deployedDirectory, Type: plan.TypeTesting, Backend: "omp"}
				}
				root := stepRoot(t, pool, phase.Admitted)
				give := func(version int, key string) intake.PlanGiven {
					given := ownersPlan(t, root.Key, root.Generation, version,
						givenTask(t, "Build and check.", "implementer", tc.role+":"+key))
					if tc.role == "prober" {
						given.Plan.Roles = append(given.Plan.Roles, plan.PlanRole{Name: "prober", Type: plan.TypeTesting, Prompt: "Probe."})
					}
					if tc.planDirectory != "" {
						given.Plan.Roles = append(given.Plan.Roles, plan.PlanRole{Name: tc.planDirectory, Type: plan.TypeTesting, Prompt: "Check."})
					}
					return given
				}
				apply := applyFacts(t, pool, engine)
				mustTake(t, "version 1", apply(planID(root.Key, root.Generation, 1), give(1, "k")))
				before := planStandingOf(t, pool, engine, root.Key, root.Generation)
				next := give(2, "j")
				if refused := plan.Refusals(next.Plan, engine.cfg.Deployment); len(refused) != 0 {
					t.Fatalf("the pure check sees no assigned numbered name, got %+v", refused)
				}
				id := planID(root.Key, root.Generation, 2)
				result := apply(id, next)
				if !collides {
					mustTake(t, "the other runtime's acceptance twin", result)
					after := planStandingOf(t, pool, engine, root.Key, root.Generation)
					if _, got := record.PlaceAgents(after.plan.Steps["a"][1], true, claim.Role(tc.role)); got != claim.Agent(tc.role+"-2") {
						t.Fatalf("the second key's effective slot = %s, want %s-2", got, tc.role)
					}
					return
				}
				var reason string
				switch {
				case tc.volume != "":
					reason = fmt.Sprintf("the role %s has the agent %s-2, whose slot would hold the volume %s, the name of a volume of the operator's pods (runtime.kubernetes.pod.volumes); Kubernetes refuses a pod with two volumes of one name.", tc.role, tc.role, tc.volume)
				case tc.planDirectory != "":
					reason = fmt.Sprintf("the plan defines the role %s, the name of the GitHub directory the tmux runtime keeps for the agent %s-2 beside its files: the claim of that role would write its file where the directory is, and the later of the two to launch fails.", tc.planDirectory, tc.role)
				default:
					reason = fmt.Sprintf("the role %s has the agent %s-2, whose GitHub directory the tmux runtime keeps beside its files as %s, the name of the deployment's role %s: the claim of that role would write its file where the directory is, and the later of the two to launch fails.", tc.role, tc.role, tc.deployedDirectory, tc.deployedDirectory)
				}
				assertPlanRefusal(t, pool, engine, root.Key, root.Generation, id, result,
					intake.PlanRefused([]plan.Refusal{{Reason: reason}}), before)
			})
		}
	}
}

// The owner's acceptance step runs on the tree architect, not a slot named acceptance.
func TestAssignedSlotChecksExcludeTheOwner(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	engine.cfg.Deployment.PodVolumes = []string{"gh-acceptance"}
	engine.cfg.Deployment.GHDirBesideFiles = true
	root := stepRoot(t, pool, phase.Admitted)
	given := ownersPlan(t, root.Key, root.Generation, 1, givenTask(t, "Build and accept.", "implementer", "acceptance:owner"))
	given.Plan.Roles = []plan.PlanRole{{Name: "acceptance-gh", Type: plan.TypeTesting, Prompt: "Check."}}
	if refused := plan.Refusals(given.Plan, engine.cfg.Deployment); len(refused) != 0 {
		t.Fatalf("the pure API check invents an acceptance slot: %+v", refused)
	}
	mustTake(t, "the owner has no acceptance slot", applyFacts(t, pool, engine)(planID(root.Key, root.Generation, 1), given))
	stored := planStandingOf(t, pool, engine, root.Key, root.Generation)
	if step := stored.plan.Steps["a"][1]; step.AgentName() != "" || step.AgentKey != "owner" {
		t.Fatalf("the owner's stored step = %+v, want no named claim", step)
	}
}

// A kept legacy step can start on its role's claim even though its stored agent name is empty.
// Its effective slot must be checked before a later version writes anything.
func TestAssignedSlotChecksIncludeLegacyStepsWithNoStoredName(t *testing.T) {
	t.Parallel()
	for _, collides := range []bool{true, false} {
		t.Run(fmt.Sprintf("collides=%t", collides), func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := returnEngine()
			root := stepRoot(t, pool, phase.Admitted)
			apply := applyFacts(t, pool, engine)
			give := func(version int) intake.PlanGiven {
				return ownersPlan(t, root.Key, root.Generation, version,
					givenTask(t, "Build and accept.", "implementer", "acceptance:owner"))
			}
			mustTake(t, "version 1", apply(planID(root.Key, root.Generation, 1), give(1)))
			if _, err := pool.Exec(t.Context(), `update plan_steps set agent = ''
				where issue = $1 and generation = $2 and task = 'a' and position = 1`, root.Key, int64(root.Generation)); err != nil {
				t.Fatalf("leave the legacy implementer with no stored name: %v", err)
			}
			before := planStandingOf(t, pool, engine, root.Key, root.Generation)
			if step := before.plan.Steps["a"][0]; step.AgentName() != "" || step.PlanAgent().Owner() {
				t.Fatalf("the legacy step = %+v, want an unnamed non-owner", step)
			}
			token, err := record.StepRunClaim("LEGION", root.Key, claim.RoleImplementer, before.plan.Steps["a"][0], true)
			if err != nil {
				t.Fatal(err)
			}
			if slot, _ := token.Slot(); slot != "implementer" {
				t.Fatalf("the legacy step runs in slot %s, want implementer", slot)
			}
			engine.cfg.Deployment.PodVolumes = []string{"gh-other"}
			if collides {
				engine.cfg.Deployment.PodVolumes = []string{"gh-implementer"}
			}
			next := give(2)
			if refused := plan.Refusals(next.Plan, engine.cfg.Deployment); len(refused) != 0 {
				t.Fatalf("the pure check sees no legacy stored slot, got %+v", refused)
			}
			id := planID(root.Key, root.Generation, 2)
			result := apply(id, next)
			if !collides {
				mustTake(t, "the non-colliding legacy slot", result)
				if step := planStandingOf(t, pool, engine, root.Key, root.Generation).plan.Steps["a"][0]; step.AgentName() != "" {
					t.Fatalf("the kept legacy step = %+v, want its stored name unchanged", step)
				}
				return
			}
			want := intake.PlanRefused([]plan.Refusal{{Reason: "the role implementer has the agent implementer, whose slot would hold the volume gh-implementer, the name of a volume of the operator's pods (runtime.kubernetes.pod.volumes); Kubernetes refuses a pod with two volumes of one name."}})
			assertPlanRefusal(t, pool, engine, root.Key, root.Generation, id, result, want, before)
		})
	}
}

// A real transition names the prober's own claim even though both steps retain key a's stored
// name. The production inventory must include that claim before the outbox attempts its start.
func TestAWorkflowStartOfASharedKeysOtherRoleHasAnInventoriedSlot(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Admitted)
	given := ownersPlan(t, root.Key, root.Generation, 1,
		givenTask(t, "Build and probe.", "implementer:a", "prober:a"))
	given.Plan.Roles = []plan.PlanRole{{Name: "prober", Type: plan.TypeTesting, Prompt: "Probe."}}
	mustTake(t, "the shared-key plan", applyFacts(t, pool, engine)(planID(root.Key, root.Generation, 1), given))
	move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	reportsAtEntry(t, pool, engine, "impl-1", root.Key, root.Generation, claim.RoleImplementer, "", stepCommitW, 0)
	starts := roleStartsOf(t, pool, root.Key, "prober")
	wantClaim := claim.Token(treeRoleToken(t, root.Key, "prober"))
	if len(starts) != 1 || starts[0].Agent != "key:a" {
		t.Fatalf("the workflow's prober starts = %+v, want one for key:a", starts)
	}
	// A start of a role's own claim names none (record.SuperviseRequest.Claim); ClaimOf is the one
	// reading of the claim a start runs on.
	if got, err := starts[0].ClaimOf("legion", root.Key); err != nil || got != wantClaim {
		t.Fatalf("the workflow's prober start runs on %s, %v, want %s", got, err, wantClaim)
	}
	st, err := store.Open(t.Context(), pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	want := map[claim.Agent]claim.Role{"implementer": claim.RoleImplementer, "prober": "prober"}
	if got, err := st.PlanAgents(t.Context(), "legion", root.Key); err != nil || !maps.Equal(got, want) {
		t.Fatalf("the production inventory of the workflow's plan = %v, %v, want %v", got, err, want)
	}
}

// Defaulting builtin roles must not erase the caller's models or runtime slot restrictions.
// Each case gives a real plan to a newly constructed engine rather than inspecting config fields.
func TestDefaultingWorkflowRolesKeepsConfiguredPlanValidation(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, role, model, refusal string
		deployment                 plan.Deployment
	}{
		{name: "a configured model stays listed", role: "prober", model: "m-one",
			deployment: plan.Deployment{Models: []string{"m-one"}, ModelsShown: []string{"m-one"}}},
		{name: "a configured pod volume still collides", role: "prober", refusal: "whose slot would hold the volume gh-prober",
			deployment: plan.Deployment{PodSlots: true, PodVolumes: []string{"gh-prober"}}},
		{name: "tmux still reserves the reviewer directory", role: "reviewer-gh", refusal: "the name of the GitHub directory",
			deployment: plan.Deployment{GHDirBesideFiles: true}},
		{name: "Kubernetes checks names with no operator volume", role: "probe-", refusal: "Kubernetes cannot use for a physical slot",
			deployment: plan.Deployment{PodSlots: true}},
		{name: "tmux keeps the shared role grammar", role: "probe-",
			deployment: plan.Deployment{GHDirBesideFiles: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			cfg := returnEngine().cfg
			cfg.Deployment = tc.deployment
			engine := New(record.NewStore(), cfg, nil)
			root := stepRoot(t, pool, phase.Admitted)
			given := ownersPlan(t, root.Key, root.Generation, 1,
				givenTask(t, "Build and check.", "implementer", tc.role))
			given.Plan.Roles = []plan.PlanRole{{Name: tc.role, Type: plan.TypeTesting, Model: tc.model, Prompt: "Check."}}
			result := applyFacts(t, pool, engine)(planID(root.Key, root.Generation, 1), given)
			if tc.refusal == "" {
				mustTake(t, "the configured plan", result)
				move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
				reportsAtEntry(t, pool, engine, "impl-pass", root.Key, root.Generation, claim.RoleImplementer, "", stepCommitW, 0)
				if task := taskOf(t, pool, engine, root.Key); task.State != record.TaskRunning ||
					task.Place != (record.TaskPlace{Kind: record.PlaceStep, Position: 2}) {
					t.Fatalf("the configured role never started after implementation: %+v", task)
				}
				return
			}
			if result.Refusal == nil || result.Refusal.Code != "PLAN_REFUSED" ||
				!strings.Contains(result.Refusal.Message, tc.refusal) {
				t.Fatalf("the plan give = %+v, want PLAN_REFUSED naming %q", result, tc.refusal)
			}
		})
	}
}
