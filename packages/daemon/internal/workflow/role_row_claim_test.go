package workflow

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A hook's role implementer names the agent that does the implementation work of the task where
// the move left it, whatever that agent's role is called (implementationAgent), as a merge
// forward's ask and a settlement's message do. In `coder tester`, coder a role of the plan of the
// type implementation, the tester's fail sends the work back to the coder's step, and the hook,
// which names the implementer and the tester, prompts the coder on the claim the start of its step
// names, and never the role implementer's own claim `…-implementer`, which no step of the task
// runs and so no agent holds. The claims come from the stored runs (roleEntryOf), not the phases
// rows that an earlier run left. The tester's step runs on the tester's own token, so its prompt
// names no claim (record.SuperviseClaimNamed), as TestAHookPromptNamesTheAgentOfItsRolesStep holds.
func TestAHookPromptOfTheImplementerReachesTheAgentOfTheImplementationStep(t *testing.T) {
	t.Parallel()
	pool, engine := migratedPool(t), stepEngine(nil)
	engine.cfg.Hooks = []Hook{{Name: "work-back", On: HookEventWorkBack, Every: 1, Roles: []claim.Role{claim.RoleImplementer, claim.RoleTester}, Prompt: "Say what you have done so far."}}
	root := stepRoot(t, pool, phase.Admitted)
	seedStepsPlanDefining(t, pool, root.Key, root.Generation, map[string]plan.Type{"coder": plan.TypeImplementation}, "coder", "tester")
	move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	move(t, pool, engine, root.Key, TriggerStepPassed, record.TaskPlace{}, record.PhaseRow{})
	move(t, pool, engine, root.Key, TriggerTesterFailed, record.TaskPlace{}, record.PhaseRow{})
	coder := roleEntryOf(t, pool, engine, root.Key, "coder").Claim
	if coder == "" || coder == claim.Token(treeRoleToken(t, root.Key, claim.RoleImplementer)) {
		t.Fatalf("coder premise = %s", coder)
	}
	prompts := hookPrompts(t, pool)
	if len(prompts) != 2 {
		t.Fatalf("hook prompts = %+v, want two", prompts)
	}
	if tester := roleEntryOf(t, pool, engine, root.Key, claim.RoleTester).Claim; tester != claim.Token(treeRoleToken(t, root.Key, claim.RoleTester)) {
		t.Fatalf("tester premise = %s, want the tester's own token", tester)
	}
	want := map[claim.Role]claim.Token{claim.RoleImplementer: coder, claim.RoleTester: ""}
	for _, prompt := range prompts {
		expected, ok := want[prompt.Role]
		if !ok || prompt.Claim != expected {
			t.Errorf("%s prompt names %s, want %s", prompt.Role, prompt.Claim, expected)
		}
		// Each role of want is prompted once: a second prompt of one role finds it gone.
		delete(want, prompt.Role)
	}
}

// A hook's roles tester and reviewer name the agent of the task's step that does that role's work
// as the role implementer does: a step of the role's type whose role is the role itself or a role
// the deployment or the plan defines, whatever it is called. In `coder auditor checker
// acceptance:owner`, auditor a role of the plan of the type review and checker one of the type
// testing, the checker's fail sends the work back to the coder's step, and the hook prompts the
// coder, the checker and the auditor, each on the claim the start of its step names: never the
// roles' own claims `…-tester` and `…-reviewer`, which no step of the task runs, and never the
// owner for the reviewer, though the owner's acceptance is of the type review too. In `coder
// checker` no step does a reviewer's work, so the firing prompts nobody for the reviewer and says
// so. Each expected claim is read from its step's stored run (roleEntryOf).
func TestAHookPromptOfATesterOrAReviewerReachesTheAgentOfThatWorksStep(t *testing.T) {
	t.Parallel()
	defined := map[string]plan.Type{"coder": plan.TypeImplementation, "auditor": plan.TypeReview, "checker": plan.TypeTesting}
	for _, tc := range []struct {
		name     string
		steps    []string
		passes   int
		want     map[claim.Role]claim.Role
		prompted string
	}{
		{"coder auditor checker acceptance:owner", []string{"coder", "auditor", "checker", "acceptance:owner"}, 2, map[claim.Role]claim.Role{claim.RoleImplementer: "coder", claim.RoleTester: "checker", claim.RoleReviewer: "auditor"},
			"implementer, tester, reviewer"},
		{"coder checker", []string{"coder", "checker"}, 1, map[claim.Role]claim.Role{claim.RoleImplementer: "coder", claim.RoleTester: "checker"}, "implementer, tester"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, engine := migratedPool(t), stepEngine(nil)
			engine.cfg.Hooks = []Hook{{Name: "work-back", On: HookEventWorkBack, Every: 1, Roles: []claim.Role{claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer}, Prompt: "Say what you have done so far."}}
			root := stepRoot(t, pool, phase.Admitted)
			seedStepsPlanDefining(t, pool, root.Key, root.Generation, defined, tc.steps...)
			move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
			for range tc.passes {
				move(t, pool, engine, root.Key, TriggerStepPassed, record.TaskPlace{}, record.PhaseRow{})
			}
			move(t, pool, engine, root.Key, TriggerStepFailed, record.TaskPlace{}, record.PhaseRow{})
			prompts := hookPrompts(t, pool)
			if len(prompts) != len(tc.want) {
				t.Fatalf("hook prompts = %+v, want %v", prompts, tc.want)
			}
			seen := map[claim.Role]bool{}
			for _, prompt := range prompts {
				worker, ok := tc.want[prompt.Role]
				if !ok || seen[prompt.Role] {
					t.Fatalf("hook prompts absent or repeated work %s: %+v", prompt.Role, prompt)
				}
				seen[prompt.Role] = true
				want := roleEntryOf(t, pool, engine, root.Key, worker).Claim
				if want == "" || want == claim.Token(treeRoleToken(t, root.Key, prompt.Role)) {
					t.Fatalf("%s worker premise = %s", worker, want)
				}
				if prompt.Claim != want {
					t.Errorf("%s prompt names %s, want %s", prompt.Role, prompt.Claim, want)
				}
			}
			if posted := firingMessages(t, pool); len(posted) != 1 || !strings.Contains(posted[0], "Prompted: "+tc.prompted+".") {
				t.Errorf("firing posted %v, want one message naming the roles it prompted, %s", posted, tc.prompted)
			}
		})
	}
}
