package workflow

import (
	"fmt"
	"maps"
	"reflect"
	"slices"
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
		name, role, volume, planDirectory string
	}{
		{name: "a numbered plan role's gh volume", role: "prober", volume: "gh-prober-2"},
		{name: "a numbered plan role's secrets volume", role: "prober", volume: "agent-secrets-key-prober-2"},
		{name: "a numbered plan role beside a plan role's file", role: "prober", planDirectory: "prober-2-gh"},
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
				default:
					reason = fmt.Sprintf("the plan defines the role %s, the name of the GitHub directory the tmux runtime keeps for the agent %s-2 beside its files: the claim of that role would write its file where the directory is, and the later of the two to launch fails.", tc.planDirectory, tc.role)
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
	given := ownersPlan(t, root.Key, root.Generation, 1, givenTask(t, "Build and accept.", "implementer", "reviewer", "acceptance:owner"))
	given.Plan.Roles = []plan.PlanRole{{Name: "acceptance-gh", Type: plan.TypeTesting, Prompt: "Check."}}
	if refused := plan.Refusals(given.Plan, engine.cfg.Deployment); len(refused) != 0 {
		t.Fatalf("the pure API check invents an acceptance slot: %+v", refused)
	}
	mustTake(t, "the owner has no acceptance slot", applyFacts(t, pool, engine)(planID(root.Key, root.Generation, 1), given))
	stored := planStandingOf(t, pool, engine, root.Key, root.Generation)
	if step := stored.plan.Steps["a"][2]; step.AgentName() != "" || step.AgentKey != "owner" {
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
					givenTask(t, "Build and accept.", "implementer", "reviewer", "acceptance:owner"))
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

func TestAWorkflowStartOfASharedKeysOtherRoleUsesTheInventoriedSlot(t *testing.T) {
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
	wantClaim := claim.Token(treeRoleToken(t, root.Key, claim.RoleImplementer))
	if len(starts) != 1 || starts[0].Agent != "key:a" {
		t.Fatalf("the workflow's prober starts = %+v, want one for key:a", starts)
	}
	if got, err := starts[0].ClaimOf("legion", root.Key); err != nil || got != wantClaim {
		t.Fatalf("the workflow's prober start runs on %s, %v, want %s", got, err, wantClaim)
	}
	st, err := store.Open(t.Context(), pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	want := map[claim.Agent]claim.Role{"implementer": claim.RoleImplementer}
	if got, err := st.PlanAgents(t.Context(), "legion", root.Key); err != nil || !maps.Equal(got, want) {
		t.Fatalf("the production inventory of the workflow's plan = %v, %v, want %v", got, err, want)
	}
}

// Defaulting builtin roles must not erase the caller's models or runtime slot restrictions.
// Each case gives a real plan to a newly constructed engine rather than inspecting config fields.
func TestDefaultingWorkflowRolesKeepsConfiguredPlanValidation(t *testing.T) {
	t.Parallel()
	besideReviewer := plan.Deployment{GHDirBesideFiles: true}
	// reviewerVolume is a deployment whose pods hold the volume of the reviewer's canonical slot, so
	// a reviewer that falls back to the name `reviewer` collides with it and one that keeps another
	// name does not.
	reviewerVolume := plan.Deployment{PodSlots: true, PodVolumes: []string{"gh-reviewer"}}
	for _, tc := range []struct {
		name, role, model, refusal string
		deployment                 plan.Deployment
		// defines are the roles the plan defines beside each role of its steps none of Legion's.
		defines   []string
		steps     []string
		heldName  claim.Agent
		heldKey   string
		claimRole claim.Role
		refuse    bool
		keep      bool
		wantNames []claim.Agent
		wantClaim claim.Agent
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
<<<<<<< HEAD
		{name: "a fresh cross-role key needs no separate reviewer directory", role: "reviewer",
			steps: []string{"implementer:k", "reviewer:k", "reviewer-gh"}, deployment: besideReviewer,
			wantNames: []claim.Agent{"implementer", "implementer", "reviewer-gh"}, wantClaim: "implementer"},
		{name: "a noncolliding cross-role key leaves unused configured pairs alone", role: "tester",
			steps: []string{"implementer:k", "tester:k", "reviewer-gh"}, deployment: besideReviewer,
			wantNames: []claim.Agent{"implementer", "implementer", "reviewer-gh"}, wantClaim: "implementer"},
||||||| merged common ancestors
		{name: "a fresh cross-role key cannot hide the reviewer directory", role: "reviewer",
			steps:      []string{"implementer:k", "reviewer:k", "reviewer-gh"},
			deployment: besideReviewer, refuse: true},
		{name: "a noncolliding cross-role key leaves unused configured pairs alone", role: "tester",
			steps: []string{"implementer:k", "tester:k", "reviewer-gh"}, deployment: besideReviewer,
			wantNames: []claim.Agent{"implementer", "implementer", "reviewer-gh"}, wantClaim: "tester"},
=======
		{name: "a noncolliding cross-role key leaves the other roles alone", role: "tester",
			steps: []string{"implementer:k", "tester:k"}, deployment: besideReviewer,
			wantNames: []claim.Agent{"implementer", "implementer"}, wantClaim: "tester"},
>>>>>>> b1118023d0dfbe5caf20db192dcf60da7b524cf3
		{name: "a numbered reviewer does not use the canonical reviewer slot", role: "reviewer",
			steps: []string{"implementer", "reviewer:k"}, deployment: besideReviewer,
			heldName: "reviewer", heldKey: "j", keep: true,
			wantNames: []claim.Agent{"implementer", "reviewer-2"}, wantClaim: "reviewer-2"},
		{name: "a retained numbered name need not spell its current role", role: "reviewer",
			steps: []string{"implementer", "reviewer:k"}, deployment: besideReviewer,
			heldName: "tester-7", heldKey: "k", keep: true,
<<<<<<< HEAD
			wantNames: []claim.Agent{"implementer", "tester-7", "reviewer-gh"}, wantClaim: "tester-7"},
		{name: "a retained claim keeps its name after a role change", role: "reviewer",
			steps: []string{"implementer", "reviewer:k", "reviewer-gh"}, deployment: besideReviewer,
			heldName: "tester-7", heldKey: "k", claimRole: claim.RoleTester,
			wantNames: []claim.Agent{"implementer", "tester-7", "reviewer-gh"}, wantClaim: "tester-7"},
||||||| merged common ancestors
			wantNames: []claim.Agent{"implementer", "tester-7", "reviewer-gh"}, wantClaim: "tester-7"},
		{name: "a retained claim owns the name before the current first step", role: "reviewer",
			steps: []string{"implementer", "reviewer:k", "reviewer-gh"}, deployment: besideReviewer,
			heldName: "tester-7", heldKey: "k", claimRole: claim.RoleTester, refuse: true},
=======
			wantNames: []claim.Agent{"implementer", "tester-7"}, wantClaim: "tester-7"},
		{name: "a retained claim owns the name before the current first step", role: "reviewer",
			refusal: "whose slot would hold the volume gh-reviewer", steps: []string{"implementer", "reviewer:k"}, deployment: reviewerVolume,
			heldName: "tester-7", heldKey: "k", claimRole: claim.RoleTester, refuse: true},
>>>>>>> b1118023d0dfbe5caf20db192dcf60da7b524cf3
		{name: "a retained claim of the current role keeps its differently spelled name", role: "reviewer",
			steps: []string{"implementer", "reviewer:k"}, deployment: reviewerVolume,
			heldName: "tester-7", heldKey: "k", claimRole: claim.RoleReviewer,
<<<<<<< HEAD
			wantNames: []claim.Agent{"implementer", "tester-7", "reviewer-gh"}, wantClaim: "tester-7"},
		{name: "the retained name can spell another role's name", role: "reviewer",
			steps: []string{"implementer", "reviewer:k", "reviewer-gh"}, deployment: besideReviewer,
			heldName: "tester", heldKey: "k", claimRole: claim.RoleReviewer,
			wantNames: []claim.Agent{"implementer", "tester", "reviewer-gh"}, wantClaim: "tester"},
||||||| merged common ancestors
			wantNames: []claim.Agent{"implementer", "tester-7", "reviewer-gh"}, wantClaim: "tester-7"},
		{name: "another canonical identity is reserved even when the claim holds this role", role: "reviewer",
			steps: []string{"implementer", "reviewer:k", "reviewer-gh"}, deployment: besideReviewer,
			heldName: "tester", heldKey: "k", claimRole: claim.RoleReviewer, refuse: true},
=======
			wantNames: []claim.Agent{"implementer", "tester-7"}, wantClaim: "tester-7"},
		{name: "another canonical identity is reserved even when the claim holds this role", role: "reviewer",
			refusal: "whose slot would hold the volume gh-reviewer", steps: []string{"implementer", "reviewer:k"}, deployment: reviewerVolume,
			heldName: "tester", heldKey: "k", claimRole: claim.RoleReviewer, refuse: true},
>>>>>>> b1118023d0dfbe5caf20db192dcf60da7b524cf3
		{name: "a materialized retained name still has its volume checked", role: "reviewer",
			steps:      []string{"implementer", "reviewer:k"},
			deployment: plan.Deployment{PodSlots: true, PodVolumes: []string{"gh-tester-7"}},
			heldName:   "tester-7", heldKey: "k", claimRole: claim.RoleTester, refuse: true},
		{name: "a retained name still needs its physical slot when its old role was dropped", role: "reviewer",
			steps:      []string{"implementer", "reviewer:k"},
<<<<<<< HEAD
			deployment: plan.Deployment{Roles: roles, PodSlots: true, PodVolumes: []string{"gh-tester-7"}},
			heldName:   "tester-7", heldKey: "k", claimRole: "retired", refuse: true},
||||||| merged common ancestors
			deployment: plan.Deployment{Roles: roles, PodSlots: true, PodVolumes: []string{"gh-tester-7"}},
			heldName:   "tester-7", heldKey: "k", claimRole: "retired",
			wantNames: []claim.Agent{"implementer", "tester-7"}, wantClaim: "reviewer"},
=======
			deployment: plan.Deployment{PodSlots: true, PodVolumes: []string{"gh-tester-7"}},
			heldName:   "tester-7", heldKey: "k", claimRole: "retired",
			wantNames: []claim.Agent{"implementer", "tester-7"}, wantClaim: "reviewer"},
>>>>>>> b1118023d0dfbe5caf20db192dcf60da7b524cf3
		{name: "a materialized retained name still has its GitHub directory checked", role: "reviewer",
			steps:      []string{"implementer", "reviewer:k"},
			deployment: plan.Deployment{GHDirBesideFiles: true}, defines: []string{"tester-7-gh"},
			heldName: "tester-7", heldKey: "k", claimRole: claim.RoleTester, refuse: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			cfg := returnEngine().cfg
			cfg.Deployment = tc.deployment
			engine := New(record.NewStore(), cfg, nil, testCore)
			root := stepRoot(t, pool, phase.Admitted)
			if tc.heldName != "" {
				if _, err := pool.Exec(t.Context(), `insert into plan_key_names (issue, name, agent_key, generation)
					values ($1, $2, $3, $4)`, root.Key, string(tc.heldName), tc.heldKey, int64(root.Generation)); err != nil {
					t.Fatalf("record the key's retained name: %v", err)
				}
			}
			if tc.claimRole != "" {
				project, err := claim.ProjectToken(root.Project)
				if err != nil {
					t.Fatal(err)
				}
				token, err := claim.AgentToken(project, root.Key, tc.heldName)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := pool.Exec(t.Context(), `insert into claims (token, project, tree, issue, role, generation,
					session, session_file, session_agent, state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
					values ($1, $2, $3, $4, $5, $6, 'earlier-key-session', '', $7, 'working', 0, 0, 0, 0)`,
					string(token), project, root.Tree, root.Key, string(tc.claimRole), int64(root.Generation), "key:"+tc.heldKey); err != nil {
					t.Fatalf("record the retained claim's owner and session agent: %v", err)
				}
			}
			words := tc.steps
			if words == nil {
				words = []string{"implementer", tc.role}
			}
			given := ownersPlan(t, root.Key, root.Generation, 1, givenTask(t, "Build and check.", words...))
			if tc.steps == nil {
				given.Plan.Roles = []plan.PlanRole{{Name: tc.role, Type: plan.TypeTesting, Model: tc.model, Prompt: "Check."}}
			} else {
				for _, name := range tc.defines {
					given.Plan.Roles = append(given.Plan.Roles, plan.PlanRole{Name: name, Type: plan.TypeTesting, Prompt: "Check."})
				}
				if refused := plan.Refusals(given.Plan, engine.cfg.Deployment); len(refused) != 0 {
					t.Fatalf("the pure check sees no assigned slots, got %+v", refused)
				}
			}
			apply := applyFacts(t, pool, engine)
			if tc.keep {
				mustTake(t, "the original assigned names", apply(planID(root.Key, root.Generation, 1), given))
				given.Plan.Version = 2
			}
			before := planStandingOf(t, pool, engine, root.Key, root.Generation)
			id := planID(root.Key, root.Generation, given.Plan.Version)
			result := apply(id, given)
			if tc.refusal == "" && !tc.refuse {
				mustTake(t, "the configured plan", result)
				if tc.wantNames != nil {
					stored := planStandingOf(t, pool, engine, root.Key, root.Generation).plan
					if got := storedAgentNames(t, stored, "a"); !slices.Equal(got, tc.wantNames) {
						t.Fatalf("the stored names = %q, want %q", got, tc.wantNames)
					}
				}
				move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
				reportsAtEntry(t, pool, engine, "impl-pass", root.Key, root.Generation, claim.RoleImplementer, "", stepCommitW, 0)
				if task := taskOf(t, pool, engine, root.Key); task.State != record.TaskRunning ||
					task.Place != (record.TaskPlace{Kind: record.PlaceStep, Position: 2}) {
					t.Fatalf("the plan-defined worker never started after implementation: %+v", task)
				}
				if tc.wantClaim != "" {
					want, err := claim.AgentToken("legion", root.Key, tc.wantClaim)
					if err != nil {
						t.Fatal(err)
					}
					if run := entryOf(t, pool, root.Key, claim.Role(tc.role)); run.Claim != want {
						t.Fatalf("the started %s run holds %s, want %s", tc.role, run.Claim, want)
					}
				}
				return
			}
			if result.Refusal == nil || result.Refusal.Code != "PLAN_REFUSED" ||
				(tc.refusal != "" && !strings.Contains(result.Refusal.Message, tc.refusal)) {
				t.Fatalf("the plan give = %+v, want PLAN_REFUSED naming %q", result, tc.refusal)
			}
			if tc.steps != nil {
				if !result.Unspent || processed(t, pool, id) {
					t.Fatalf("the refused plan is spent or marked applied: %+v", result)
				}
				if after := planStandingOf(t, pool, engine, root.Key, root.Generation); !reflect.DeepEqual(after, before) {
					t.Fatalf("the refused plan changed the record:\n before %+v\n after  %+v", before, after)
				}
			}
		})
	}
}
