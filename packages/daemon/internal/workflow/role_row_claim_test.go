package workflow

import (
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// roleRowClaims is, for every row of kind issue's outbox holds, oldest first, the role it is
// addressed to, the claim it names ("" for none) and whether its task follows, read from the row's
// JSON as the outbox decodes it.
func roleRowClaims(t *testing.T, pool *pgxpool.Pool, issue, kind string) []struct{ role, claim, follows string } {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select payload->>'role',coalesce(payload->>'claim',''),coalesce(payload->>'taskFollows','false') from outbox where issue=$1 and kind=$2 order by id`, issue, kind)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []struct{ role, claim, follows string }
	for rows.Next() {
		var row struct{ role, claim, follows string }
		if err := rows.Scan(&row.role, &row.claim, &row.follows); err != nil {
			t.Fatal(err)
		}
		got = append(got, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return got
}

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
	prompts := roleRowClaims(t, pool, root.Key, string(record.OutboxKindHookPrompt))
	if len(prompts) != 2 {
		t.Fatalf("hook prompts = %+v, want two", prompts)
	}
	if tester := roleEntryOf(t, pool, engine, root.Key, claim.RoleTester).Claim; tester != claim.Token(treeRoleToken(t, root.Key, claim.RoleTester)) {
		t.Fatalf("tester premise = %s, want the tester's own token", tester)
	}
	want := map[string]claim.Token{string(claim.RoleImplementer): coder, string(claim.RoleTester): ""}
	for _, prompt := range prompts {
		if expected, ok := want[prompt.role]; !ok || prompt.claim != string(expected) {
			t.Errorf("%s prompt names %s, want %s", prompt.role, prompt.claim, expected)
		}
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
		name   string
		steps  []string
		passes int
		want   map[claim.Role]claim.Role
	}{
		{"coder auditor checker acceptance:owner", []string{"coder", "auditor", "checker", "acceptance:owner"}, 2, map[claim.Role]claim.Role{claim.RoleImplementer: "coder", claim.RoleTester: "checker", claim.RoleReviewer: "auditor"}},
		{"coder checker", []string{"coder", "checker"}, 1, map[claim.Role]claim.Role{claim.RoleImplementer: "coder", claim.RoleTester: "checker"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool, engine := migratedPool(t), stepEngine(nil)
			engine.cfg.Hooks = []Hook{{Name: "work-back", On: HookEventWorkBack, Every: 1, Roles: []claim.Role{claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer}, Prompt: "Say what you have done so far."}}
			root := stepRoot(t, pool, phase.Admitted)
			seedStepsPlanDefining(t, pool, root.Key, root.Generation, defined, tc.steps...)
			move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
			for range tc.passes {
				move(t, pool, engine, root.Key, TriggerStepPassed, record.TaskPlace{}, record.PhaseRow{})
			}
			move(t, pool, engine, root.Key, TriggerStepFailed, record.TaskPlace{}, record.PhaseRow{})
			prompts := roleRowClaims(t, pool, root.Key, string(record.OutboxKindHookPrompt))
			if len(prompts) != len(tc.want) {
				t.Fatalf("hook prompts = %+v, want %v", prompts, tc.want)
			}
			for _, prompt := range prompts {
				worker, ok := tc.want[claim.Role(prompt.role)]
				if !ok {
					t.Fatalf("hook prompts absent work %s: %+v", prompt.role, prompt)
				}
				want := roleEntryOf(t, pool, engine, root.Key, worker).Claim
				if want == "" || want == claim.Token(treeRoleToken(t, root.Key, claim.Role(prompt.role))) {
					t.Fatalf("%s worker premise = %s", worker, want)
				}
				if prompt.claim != string(want) {
					t.Errorf("%s prompt names %s, want %s", prompt.role, prompt.claim, want)
				}
			}
			if posted := firingMessages(t, pool); len(posted) != 1 {
				t.Errorf("firing posted %v, want one message", posted)
			}
		})
	}
}
