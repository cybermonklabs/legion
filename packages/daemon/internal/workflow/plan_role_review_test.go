package workflow

import (
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/reviewround"
)

const (
	// stepCommitW is the commit the implementer's first run pushes.
	stepCommitW = "1111111111111111111111111111111111111111"
	// stepCommitX is the commit a review step's first round reads.
	stepCommitX = "2222222222222222222222222222222222222222"
	// stepCommitY is the commit the implementer pushes after the review step's fail.
	stepCommitY = "3333333333333333333333333333333333333333"
)

// reportsAtEntry applies role's completion of key at generation with verdict and commit, carrying
// entry as the route carries the entry the claim serves, under id, from the claim the role's row
// names (the claim the start of its step wrote there), else role's own claim, and fails the test on
// a refusal. An implementer's completion names the handoff record id.
func reportsAtEntry(t *testing.T, pool *pgxpool.Pool, engine *Engine, id, key string, generation uint64, role claim.Role, verdict, commit string, entry int64) {
	t.Helper()
	worker := claim.Token(treeRoleToken(t, key, role))
	if row := roleRowOf(t, pool, engine, key, role); row.Claim != "" {
		worker = row.Claim
	}
	fact := intake.HandoffComplete{Generation: generation, Issue: key, Role: role, Claim: worker, Summary: "reported",
		Commit: commit, Verdict: verdict, Entry: entry}
	if role == claim.RoleImplementer {
		fact.HandoffRecord, fact.HandoffVersion = id, 1
	}
	if result := applyFacts(t, pool, engine)(id, fact); result.Refusal != nil {
		t.Fatalf("the %s's completion %s of %s was refused: %+v", role, id, key, result.Refusal)
	}
}

// stepReviewedHead is the commit the newest run of role's review step of key read, as role's
// phases row of the highest entry holds it (phases.reviewed_head, which recordStepReview writes).
func stepReviewedHead(t *testing.T, pool *pgxpool.Pool, key string, role claim.Role) string {
	t.Helper()
	var head string
	if err := pool.QueryRow(t.Context(), `select reviewed_head from phases where issue = $1 and role = $2 order by entry desc limit 1`,
		key, string(role)).Scan(&head); err != nil {
		t.Fatalf("read the reviewed commit of the %s's step of %s: %v", role, key, err)
	}
	return head
}

// A step of the type review whose role the owner's plan defines gets the commit its run before
// read, as a reviewer and a role of the deployment's do: the plan defines
// critic, of the type review, and task a is `implementer critic`; the critic's first task names no
// commit, it fails at X, the implementer pushes Y, and the critic's second task names X. The
// deployment defines no critic, so the type that keeps the commit is the one the plan's role block
// gives the step. The two controls stay in the suite: with the commit the critic's phases row holds
// cleared between the rounds, the second task names none, so the commit comes from that row alone;
// and with the role of the type testing no commit is kept, so the commit follows the role's type.
func TestAReviewStepOfARoleOfAPlanGetsTheCommitTheReviewBeforeItRead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		typ     plan.Type
		cleared bool
		names   bool
	}{
		{"the critic, of the type review", plan.TypeReview, false, true},
		{"the control: the critic with its step's commit cleared between the rounds", plan.TypeReview, true, false},
		{"the control: the critic of the type testing", plan.TypeTesting, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			engine := returnEngine()
			if _, defined := engine.cfg.Deployment.Roles["critic"]; defined {
				t.Fatal("the engine's deployment defines critic, want it a role of the plan alone")
			}
			root := stepRoot(t, pool, phase.Admitted)
			key, gen := root.Key, root.Generation
			given := ownersPlan(t, key, gen, 1, givenTask(t, "Build the widget, then criticise it.", "implementer", "critic"))
			given.Plan.Roles = []plan.PlanRole{{Name: "critic", Type: tc.typ, Prompt: "# Critic\n\nCriticise the change."}}
			mustTake(t, "the plan that defines critic", applyFacts(t, pool, engine)(planID(key, gen, 1), given))
			stored := planStandingOf(t, pool, engine, key, gen)
			if got, want := stepsOfTask(stored.plan, "a"), []string{"implementer/implementation", "critic/" + string(tc.typ)}; !slices.Equal(got, want) {
				t.Fatalf("the steps of a = %v, want %v: the critic's step is stored with the type its plan gives it", got, want)
			}

			move(t, pool, engine, key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
			reportsAtEntry(t, pool, engine, "impl-1", key, gen, claim.RoleImplementer, "", stepCommitW, 0)
			first := roleRowOf(t, pool, engine, key, "critic")
			if first.EntryTask == "" {
				t.Fatalf("the critic's row after the implementer's pass = %+v, want the task of its first start", first)
			}
			if strings.Contains(first.EntryTask, reviewround.CommitLabel) {
				t.Fatalf("the critic's first task = %q, want no %s", first.EntryTask, reviewround.CommitLabel)
			}
			reportsAtEntry(t, pool, engine, "fail-1", key, gen, "critic", "fail", stepCommitX, first.Entry)
			kept := stepCommitX
			if tc.typ != plan.TypeReview {
				kept = ""
			}
			if head := stepReviewedHead(t, pool, key, "critic"); head != kept {
				t.Fatalf("the critic's step holds the commit %q after its fail at %s, want %q", head, stepCommitX, kept)
			}
			if tc.cleared {
				if _, err := pool.Exec(t.Context(), "update phases set reviewed_head = '' where issue = $1 and role = 'critic'", key); err != nil {
					t.Fatalf("clear the step's commit: %v", err)
				}
			}
			reportsAtEntry(t, pool, engine, "impl-2", key, gen, claim.RoleImplementer, "", stepCommitY, 0)

			// Each task is the one the critic's row holds for its entry (EntryTask), which each start
			// writes beside the entry it raises.
			second := roleRowOf(t, pool, engine, key, "critic")
			if second.Entry <= first.Entry {
				t.Fatalf("the critic stands on entry %d after the implementer's second pass, want one above %d", second.Entry, first.Entry)
			}
			says := reviewedPartOf(stepCommitX)
			if got := strings.Contains(second.EntryTask, says); got != tc.names {
				t.Fatalf("the critic's second task = %q; saying %q is %t, want %t", second.EntryTask, says, got, tc.names)
			}
			if !tc.names && strings.Contains(second.EntryTask, reviewround.CommitLabel) {
				t.Fatalf("the critic's second task = %q, want no %s", second.EntryTask, reviewround.CommitLabel)
			}
		})
	}
}

// The type the plan in force gives a step decides both commit sentences of a role of the plan,
// never the type its phases rows were written under: the critic runs steps 2 and 3 of task a as two
// agents, step 2's row holds the commit its review read, and step 3's row holds none. Where the plan
// gives the critic the type review, step 2's task names its own commit and step 3's the commit
// step 2's agent read; where a later version gives it the type testing, the same rows name neither,
// as a stopped task's critic after such a version (the engine drives that change in
// TestAPlanRoleChangedFromReviewToTestingReceivesNoReviewedCommit).
func TestTheTypeOfTheStepInForceDecidesBothCommitSentences(t *testing.T) {
	t.Parallel()
	const task = "Check the change."
	planOf := func(typ plan.Type) *record.StoredPlan {
		return &record.StoredPlan{Steps: map[string][]record.PlanStep{"a": {
			{Task: "a", Position: 1, Role: "implementer", Type: plan.TypeImplementation},
			{Task: "a", Position: 2, Role: "critic", Type: typ, AgentKey: "one"},
			{Task: "a", Position: 3, Role: "critic", Type: typ, AgentKey: "two"},
		}}}
	}
	reviewed := record.PhaseRow{Role: "critic", Claim: "legion-acme-k-1-critic", StepTask: "a", StepPlace: 2, ReviewedHead: stepCommitX}
	unreviewed := record.PhaseRow{Role: "critic", Claim: "legion-acme-k-1-critic-2", StepTask: "a", StepPlace: 3}
	rows := []record.PhaseRow{reviewed, unreviewed}
	for _, tc := range []struct {
		name string
		typ  plan.Type
		row  record.PhaseRow
		want string
	}{
		{"a review step whose row holds a commit", plan.TypeReview, reviewed, task + reviewround.CommitSentence(stepCommitX)},
		{"a review step after another agent's review", plan.TypeReview, unreviewed, task + reviewround.AnotherAgentsSentence(stepCommitX)},
		{"a testing step whose row holds a commit", plan.TypeTesting, reviewed, task},
		{"a testing step after another agent's review", plan.TypeTesting, unreviewed, task},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			stored := planOf(tc.typ)
			if typ := stepTypeOf(stored, tc.row); typ != tc.typ {
				t.Fatalf("stepTypeOf(step %d) = %q, want %q", tc.row.StepPlace, typ, tc.typ)
			}
			if got := namingTheReviewRound(task, "critic", phase.Step, stored, tc.row, rows); got != tc.want {
				t.Errorf("the critic's task at step %d = %q, want %q", tc.row.StepPlace, got, tc.want)
			}
		})
	}

	// Entries omit the role's own claim; older rows can still store its explicit token.
	for _, tc := range []struct {
		name          string
		before, after claim.Token
		want          string
	}{
		{"a numbered agent after the role's own claim", "", unreviewed.Claim, stepCommitX},
		{"the role's own claim after a numbered agent", unreviewed.Claim, "", stepCommitX},
		{"the role's own claim at both steps", "", "", ""},
		{"an explicit own claim before an omitted own claim", reviewed.Claim, "", ""},
		{"an omitted own claim before an explicit own claim", "", reviewed.Claim, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			before, after := reviewed, unreviewed
			before.Claim, after.Claim = tc.before, tc.after
			want := task + reviewround.AnotherAgentsSentence(tc.want)
			if got := namingTheReviewRound(task, "critic", phase.Step, planOf(plan.TypeReview), after, []record.PhaseRow{before, after}); got != want {
				t.Errorf("the review task = %q, want %q", got, want)
			}
		})
	}
}
