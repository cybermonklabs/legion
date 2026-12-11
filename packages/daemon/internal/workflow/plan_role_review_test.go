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
	if run := roleEntryOf(t, pool, engine, key, role); run.Claim != "" {
		worker = run.Claim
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
			first := roleEntryOf(t, pool, engine, key, "critic")
			if first.Entry.Task == "" {
				t.Fatalf("the critic's run after the implementer's pass = %+v, want its first task", first)
			}
			if strings.Contains(first.Entry.Task, reviewround.CommitLabel) {
				t.Fatalf("the critic's first task = %q, want no %s", first.Entry.Task, reviewround.CommitLabel)
			}
			reportsAtEntry(t, pool, engine, "fail-1", key, gen, "critic", "fail", stepCommitX, first.Entry.Entry)
			kept := stepCommitX
			if tc.typ != plan.TypeReview {
				kept = ""
			}
			if head := rowNowOf(t, pool, key, "critic").ReviewedHead; head != kept {
				t.Fatalf("the critic's step holds the commit %q after its fail at %s, want %q", head, stepCommitX, kept)
			}
			if tc.cleared {
				if _, err := pool.Exec(t.Context(), "update phases set reviewed_head = '', reviewed_heads = '{}'::jsonb where issue = $1 and role = 'critic'", key); err != nil {
					t.Fatalf("clear the step's commit: %v", err)
				}
			}
			reportsAtEntry(t, pool, engine, "impl-2", key, gen, claim.RoleImplementer, "", stepCommitY, 0)

			// Each start stores the entry and task on its actual run.
			second := roleEntryOf(t, pool, engine, key, "critic")
			if second.Entry.Entry <= first.Entry.Entry {
				t.Fatalf("the critic stands on entry %d, want above %d", second.Entry.Entry, first.Entry.Entry)
			}
			says := reviewedPartOf(stepCommitX)
			if got := strings.Contains(second.Entry.Task, says); got != tc.names {
				t.Fatalf("the critic's second task = %q; saying %q is %t, want %t", second.Entry.Task, says, got, tc.names)
			}
			if !tc.names && strings.Contains(second.Entry.Task, reviewround.CommitLabel) {
				t.Fatalf("the critic's second task = %q, want no %s", second.Entry.Task, reviewround.CommitLabel)
			}
		})
	}
}

// A later plan version can move the critic to step 3 while step 2's historical row remains.
// Only the current step's type decides its sentence, not the type that wrote those older rows.
func TestTheTypeOfTheStepInForceDecidesBothCommitSentences(t *testing.T) {
	t.Parallel()
	const task = "Check the change."
	planOf := func(typ plan.Type, at int) *record.StoredPlan {
		steps := []record.PlanStep{
			{Task: "a", Position: 1, Role: "implementer", Type: plan.TypeImplementation},
			{Task: "a", Position: 2, Role: "tester", Type: plan.TypeTesting},
			{Task: "a", Position: 3, Role: "critic", Type: typ, AgentKey: "two"},
		}
		if at == 2 {
			steps = steps[:2]
			steps[1] = record.PlanStep{Task: "a", Position: 2, Role: "critic", Type: typ, AgentKey: "one"}
		}
		return &record.StoredPlan{Steps: map[string][]record.PlanStep{"a": steps}}
	}
	reviewed := record.PhaseRow{Role: "critic", Claim: "legion-acme-k-1-critic", StepTask: "a", StepPlace: 2, ReviewedHead: stepCommitX}
	unreviewed := record.PhaseRow{Role: "critic", Claim: "legion-acme-k-1-critic-2", StepTask: "a", StepPlace: 3}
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
			stored := planOf(tc.typ, tc.row.StepPlace)
			if typ := stepTypeOf(stored, tc.row); typ != tc.typ {
				t.Fatalf("stepTypeOf(step %d) = %q, want %q", tc.row.StepPlace, typ, tc.typ)
			}
			if got := namingTheReviewRound(task, "critic", phase.Step, stored, tc.row, stepCommitX, 0); got != tc.want {
				t.Errorf("the critic's task at step %d = %q, want %q", tc.row.StepPlace, got, tc.want)
			}
		})
	}
}

// Each version has one critic step. Moving it preserves the same agent's history, but a key
// change must not turn the previous agent's review into this agent's own, at either position.
func TestDistinctReviewAgentsKeepOnlyTheirOwnReviewedCommit(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, key string
		moved     bool
	}{
		{"another agent at a new position", "two", true},
		{"the same agent at a new position", "one", true},
		{"another agent at the same position", "two", false},
		{"the same agent at the same position", "one", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := returnEngine()
			root := stepRoot(t, pool, phase.Admitted)
			key, generation := root.Key, root.Generation
			give := func(version int, text string, steps ...string) {
				given := ownersPlan(t, key, generation, version, givenTask(t, text, steps...))
				given.Plan.Roles = []plan.PlanRole{{Name: "critic", Type: plan.TypeReview, Prompt: "Review the change."}}
				mustTake(t, "the critic plan", applyFacts(t, pool, engine)(planID(key, generation, version), given))
			}
			give(1, "Build and review.", "implementer", "critic:one")
			move(t, pool, engine, key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
			reportsAtEntry(t, pool, engine, "impl-first", key, generation, claim.RoleImplementer, "", stepCommitW, 0)
			first := roleEntryOf(t, pool, engine, key, "critic")
			reportsAtEntry(t, pool, engine, "critic-one-fail", key, generation, "critic", "fail", stepCommitX, first.Entry.Entry)
			mustTake(t, "stop", applyFacts(t, pool, engine)("stop", ownersStop(t, root, "a")))
			steps := []string{"implementer", "critic:" + tc.key}
			if tc.moved {
				steps = []string{"implementer", "tester", "critic:" + tc.key}
			}
			give(2, "Build and review the updated change.", steps...)
			reportsAtEntry(t, pool, engine, "impl-again", key, generation, claim.RoleImplementer, "", stepCommitY, 0)
			if tc.moved {
				tester := roleEntryOf(t, pool, engine, key, claim.RoleTester)
				testerClaim := claim.Token(treeRoleToken(t, key, claim.RoleTester))
				mustTake(t, "tester pass", applyFacts(t, pool, engine)("tester-pass", intake.HandoffComplete{
					Generation: generation, Issue: key, Role: claim.RoleTester, Claim: testerClaim,
					Verdict: "pass", Commit: stepCommitY, Entry: tester.Entry.Entry, HandoffRecord: "test-1", HandoffVersion: 1,
				}))
			}
			second := roleRowOf(t, pool, engine, key, "critic")
			secondRun := roleEntryOf(t, pool, engine, key, "critic")
			own := tc.key == "one"
			if got := strings.Contains(secondRun.Entry.Task, reviewround.CommitSentence(stepCommitX)); got != own {
				t.Fatalf("the critic's next task = %q, own history = %t, want %t", secondRun.Entry.Task, got, own)
			}
			if tc.moved && !own && !strings.HasSuffix(secondRun.Entry.Task, reviewround.AnotherAgentsSentence(stepCommitX)) {
				t.Fatalf("the new agent's task names no earlier agent's review: %s", secondRun.Entry.Task)
			}
			if (second.ReviewedHead != "") != own {
				t.Fatalf("the new entry's reviewed head = %q, want history only for the same agent", second.ReviewedHead)
			}
			if tc.moved {
				if !own {
					reportsAtEntry(t, pool, engine, "critic-two-fail", key, generation, "critic", "fail", stepCommitY, secondRun.Entry.Entry)
				}
				mustTake(t, "stop before the third version", applyFacts(t, pool, engine)("stop-again", ownersStop(t, root, "a")))
				third := ownersPlan(t, key, generation, 3, givenTask(t, "Review in a replacement task.", "implementer", "critic:one"))
				third.Plan.Tasks[0].ID = "b"
				third.Plan.Roles = []plan.PlanRole{{Name: "critic", Type: plan.TypeReview, Prompt: "Review the change."}}
				mustTake(t, "the replacement task", applyFacts(t, pool, engine)(planID(key, generation, 3), third))
				reportsAtEntry(t, pool, engine, "impl-third", key, generation, claim.RoleImplementer, "", stepCommitY, 0)
				returned := roleRowOf(t, pool, engine, key, "critic")
				returnedTask := roleEntryOf(t, pool, engine, key, "critic").Entry.Task
				if returned.StepTask != "b" || returned.ReviewedHead != "" || len(returned.Reviews) != 0 ||
					strings.Contains(returnedTask, reviewround.CommitLabel) ||
					strings.Contains(returnedTask, reviewround.AnotherAgentsSentence(stepCommitX)) ||
					strings.Contains(returnedTask, reviewround.AnotherAgentsSentence(stepCommitY)) {
					t.Fatalf("the replacement task inherited review history from task a: %+v", returned)
				}
			}
		})
	}
}

// The builtin reviewer's GitHub decision can leave the own claim implicit on its phases row.
// A later key keeps that head only for the same agent, just as a custom review completion does.
func TestAReviewerKeyChangeDoesNotInheritAnotherAgentsReviewedHead(t *testing.T) {
	t.Parallel()
	for _, agent := range []string{"one", "two"} {
		t.Run(agent, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := returnEngine()
			root := stepRoot(t, pool, phase.Admitted)
			give := func(version int, key, text string) {
				given := ownersPlan(t, root.Key, root.Generation, version,
					givenTask(t, text, "implementer", "reviewer:"+key))
				mustTake(t, "reviewer plan", applyFacts(t, pool, engine)(planID(root.Key, root.Generation, version), given))
			}
			give(1, "one", "Build and review.")
			seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: "sjawhar/legion", Number: 42,
				Branch: claim.IssueBranch(root.Key), HeadSHA: stepCommitX, Failing: []string{}})
			move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
			reportsAtEntry(t, pool, engine, "impl-one", root.Key, root.Generation, claim.RoleImplementer, "", stepCommitX, 0)
			// A row written before stored-run entry ownership can leave its own claim implicit.
			legacy := roleRowOf(t, pool, engine, root.Key, claim.RoleReviewer)
			legacy.Claim = ""
			seedPhase(t, pool, legacy)
			seedClaimSession(t, pool, reviewClaim, "ses-reviewer")
			applyRefusingNothing(t, pool, engine, reviewAt(t, pool, 1, "changes_requested", stepCommitX, reviewTestedAt))
			first := rowNowOf(t, pool, root.Key, claim.RoleReviewer)
			if first.ReviewedHead != stepCommitX || first.Claim != "" {
				t.Fatalf("the first review did not leave implicit-own history: %+v", first)
			}
			mustTake(t, "stop", applyFacts(t, pool, engine)("stop", ownersStop(t, root, "a")))
			give(2, agent, "Build and review the updated change.")
			reportsAtEntry(t, pool, engine, "impl-two", root.Key, root.Generation, claim.RoleImplementer, "", stepCommitY, 0)
			next := roleRowOf(t, pool, engine, root.Key, claim.RoleReviewer)
			nextRun := roleEntryOf(t, pool, engine, root.Key, claim.RoleReviewer)
			want := ""
			if agent == "one" {
				want = stepCommitX
			}
			if next.ReviewedHead != want || !strings.HasSuffix(nextRun.Entry.Task, reviewround.Sentences(want, nextRun.Entry.Entry)) {
				t.Fatalf("the next reviewer inherited or lost another agent's history: %+v, want %q", next, want)
			}
		})
	}
}

// Entry counters belong to roles. Even a shared claim key must not let one role's high counter
// replace another role's own review, or supply its other-agent sentence.
func TestReviewHistoryKeepsRoleEntryCountersSeparate(t *testing.T) {
	t.Parallel()
	issue := record.Issue{Key: "LEGION-208", Project: "LEGION", Phase: phase.Step}
	shared := claim.Token(treeRoleToken(t, issue.Key, "critic"))
	steps := []record.PlanStep{
		{Task: "a", Position: 1, Role: "critic", Type: plan.TypeReview},
		{Task: "a", Position: 2, Role: "auditor", Type: plan.TypeReview},
		{Task: "a", Position: 3, Role: "critic", Type: plan.TypeReview},
		{Task: "a", Position: 4, Role: "auditor", Type: plan.TypeReview},
	}
	stored := &record.StoredPlan{Steps: map[string][]record.PlanStep{"a": steps}}
	for _, tc := range []struct {
		role      claim.Role
		place     int
		head      string
		otherHead string
	}{
		{role: "critic", place: 3, head: stepCommitX, otherHead: stepCommitY},
		{role: "auditor", place: 4, head: stepCommitY, otherHead: stepCommitX},
	} {
		for _, hasOwn := range []bool{true, false} {
			name := string(tc.role) + "/new agent"
			if hasOwn {
				name = string(tc.role) + "/returning agent"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				rows := []record.PhaseRow{
					{Issue: issue.Key, Role: "critic", Claim: shared, StepTask: "a", StepPlace: 1, Entry: 1,
						ReviewedHead: stepCommitX, Reviews: map[claim.Token]record.ReviewRead{shared: {Head: stepCommitX, Entry: 1}}},
					{Issue: issue.Key, Role: "auditor", Claim: shared, StepTask: "a", StepPlace: 2, Entry: 100,
						ReviewedHead: stepCommitY, Reviews: map[claim.Token]record.ReviewRead{shared: {Head: stepCommitY, Entry: 100}}},
					{Issue: issue.Key, Role: tc.role, Claim: shared, StepTask: "a", StepPlace: tc.place},
				}
				token := shared
				if !hasOwn {
					token = claim.Token(treeRoleToken(t, issue.Key, tc.role)) + "-2"
				}
				walk := Walk{Stored: true, Task: "a", Steps: steps, Place: record.TaskPlace{Kind: record.PlaceStep, Position: tc.place}}
				engine := returnEngine()
				row, err := engine.stepRunRow(t.Context(), nil, issue, walk, rows, record.RoleRowNow(rows, nil, issue.Key, tc.role), tc.role, token)
				if err != nil {
					t.Fatal(err)
				}
				row.Claim = token
				wantOwn, wantOther := "", tc.head
				if hasOwn {
					wantOwn, wantOther = tc.head, ""
				}
				other, err := otherReviewForRound(issue, phase.Step, stored, rows, row)
				if err != nil {
					t.Fatal(err)
				}
				if row.ReviewedHead != wantOwn || other != wantOther {
					t.Fatalf("own head %q, other head %q; want %q, %q", row.ReviewedHead, other, wantOwn, wantOther)
				}
				task := namingTheReviewRound("Review.", tc.role, phase.Step, stored, row, other, 0)
				if strings.Contains(task, tc.otherHead) {
					t.Fatalf("the task received another role's review: %s", task)
				}
			})
		}
	}
}
