package workflow

import (
	"bytes"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/reviewround"
)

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
			first := roleEntryRowOf(t, pool, engine, key, "critic")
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
			if head := rowNowOf(t, pool, key, "critic").ReviewedHead; head != kept {
				t.Fatalf("the critic's step holds the commit %q after its fail at %s, want %q", head, stepCommitX, kept)
			}
			if tc.cleared {
				if _, err := pool.Exec(t.Context(), "update phases set reviewed_head = '', reviewed_heads = '{}'::jsonb where issue = $1 and role = 'critic'", key); err != nil {
					t.Fatalf("clear the step's commit: %v", err)
				}
			}
			reportsAtEntry(t, pool, engine, "impl-2", key, gen, claim.RoleImplementer, "", stepCommitY, 0)
			second := roleEntryRowOf(t, pool, engine, key, "critic")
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

// A review step of a role of the plan moves the commit its agent read only where stepCommitStays
// gives no reason, and otherwise logs that reason with the completion's fields and leaves the
// agent's earlier head where it stands, so the step's next task still names it: the
// critic, a role of the plan of the type review, fails at X on its first entry, the implementer
// pushes Y, and the critic completes its second entry at a commit not spelled as a head (Y's short
// form), at entry 0, or with the entry's task taken off its row. The controls stay in the suite: a
// head of the entry that stands moves the commit to Y and logs nothing, and a role of the
// deployment of the same name keeps main's branch, whose completion of entry 0 writes nothing and
// logs nothing.
func TestAPlanRolesReviewStepMovesNoCommitOutsideItsFences(t *testing.T) {
	t.Parallel()
	// stays begins the line a role of the plan's review step logs where its completion moves no
	// reviewed commit (stepCommitStaysLog), followed by its reason (stepCommitStays).
	const stays = "workflow: a review step's completion moves no reviewed commit: "
	// stepCommitZ is the commit the implementer pushes after the critic's second completion.
	const stepCommitZ = "4444444444444444444444444444444444444444"
	for _, tc := range []struct {
		name       string
		deployment bool
		commit     string
		// zero has the critic's second completion carry entry 0, not the entry its row stands on.
		zero bool
		// taskless takes the entry's task off the critic's row before its second completion.
		taskless bool
		want     string
		// why is the reason logged after stays, nil for no line.
		why func(standing int64) string
	}{
		{name: "a commit not spelled as a head", commit: stepCommitY[:7], want: stepCommitX,
			why: func(int64) string { return "its commit is not spelled as a head is" }},
		{name: "a completion of entry 0", commit: stepCommitY, zero: true, want: stepCommitX,
			why: func(standing int64) string {
				return fmt.Sprintf("it completes entry 0 and the step's row stands at entry %d", standing)
			}},
		{name: "a row that holds no entry's task", commit: stepCommitY, taskless: true, want: stepCommitX,
			why: func(int64) string { return "the step's row holds no entry's task" }},
		{name: "the control: a head of the entry that stands", commit: stepCommitY, want: stepCommitY},
		{name: "the control: a role of the deployment, a completion of entry 0", deployment: true, commit: stepCommitY, zero: true, want: stepCommitX},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			var logs bytes.Buffer
			engine := returnEngine()
			if tc.deployment {
				engine = deploymentEngine()
			}
			engine.log = slog.New(slog.NewTextHandler(&logs, nil))
			root := stepRoot(t, pool, phase.Admitted)
			key, gen := root.Key, root.Generation
			if tc.deployment {
				seedStepsPlan(t, pool, key, gen, "implementer", "critic")
				if _, err := pool.Exec(t.Context(), "update plan_steps set type = 'review' where issue = $1 and task = 'a' and position = 2", key); err != nil {
					t.Fatalf("store the type of the critic: %v", err)
				}
			} else {
				given := ownersPlan(t, key, gen, 1, givenTask(t, "Build the widget, then criticise it.", "implementer", "critic"))
				given.Plan.Roles = []plan.PlanRole{{Name: "critic", Type: plan.TypeReview, Prompt: "# Critic\n\nCriticise the change."}}
				mustTake(t, "the plan that defines critic", applyFacts(t, pool, engine)(planID(key, gen, 1), given))
			}
			if got := engine.keepsOneCommit(walkOf(t, pool, engine, key), "critic"); got != tc.deployment {
				t.Fatalf("the critic keeps one commit = %t, want %t: it is a role of the deployment only where the case says so", got, tc.deployment)
			}

			move(t, pool, engine, key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
			reportsAtEntry(t, pool, engine, "impl-1", key, gen, claim.RoleImplementer, "", stepCommitW, 0)
			first := roleEntryRowOf(t, pool, engine, key, "critic")
			reportsAtEntry(t, pool, engine, "fail-1", key, gen, "critic", "fail", stepCommitX, first.Entry)
			reportsAtEntry(t, pool, engine, "impl-2", key, gen, claim.RoleImplementer, "", stepCommitY, 0)
			second := roleEntryRowOf(t, pool, engine, key, "critic")
			if second.ReviewedHead != stepCommitX || second.Entry <= first.Entry {
				t.Fatalf("the critic's second entry is %d holding the commit %q, want an entry above %d holding %s", second.Entry, second.ReviewedHead, first.Entry, stepCommitX)
			}
			if tc.taskless {
				if _, err := pool.Exec(t.Context(), "update step_starts set entry_task = '' where issue = $1 and generation = $2 and task = 'a' and kind = 'step' and place = 2 and entry = $3", key, int64(gen), second.Entry); err != nil {
					t.Fatalf("take the task off the critic's run: %v", err)
				}
			}
			entry := second.Entry
			if tc.zero {
				entry = 0
			}
			logs.Reset()
			reportsAtEntry(t, pool, engine, "fail-2", key, gen, "critic", "fail", tc.commit, entry)

			if head := rowNowOf(t, pool, key, "critic").ReviewedHead; head != tc.want {
				t.Fatalf("the critic's step holds the commit %q after its completion of entry %d at %q, want %q", head, entry, tc.commit, tc.want)
			}
			lines := strings.Count(logs.String(), stays)
			if tc.why == nil {
				if lines != 0 {
					t.Fatalf("logs = %s, want no line that the completion moves no reviewed commit", logs.String())
				}
			} else {
				want := stays + tc.why(second.Entry)
				fields := fmt.Sprintf("issue=%s role=critic task=a step=2 commit=%s completion_entry=%d entry=%d", key, tc.commit, entry, second.Entry)
				if lines != 1 || !strings.Contains(logs.String(), want) || !strings.Contains(logs.String(), fields) {
					t.Fatalf("logs = %s, want the one line %q with %s", logs.String(), want, fields)
				}
			}

			reportsAtEntry(t, pool, engine, "impl-3", key, gen, claim.RoleImplementer, "", stepCommitZ, 0)
			if third := roleEntryRowOf(t, pool, engine, key, "critic"); !strings.Contains(third.EntryTask, reviewedPartOf(tc.want)) {
				t.Fatalf("the critic's third task = %q, want it to name %s", third.EntryTask, tc.want)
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
			if got := namingTheReviewRound(task, "critic", phase.Step, stored, tc.row, stepCommitX); got != tc.want {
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
			first := roleEntryRowOf(t, pool, engine, key, "critic")
			reportsAtEntry(t, pool, engine, "critic-one-fail", key, generation, "critic", "fail", stepCommitX, first.Entry)
			mustTake(t, "stop", applyFacts(t, pool, engine)("stop", ownersStop(t, root, "a")))
			steps := []string{"implementer", "critic:" + tc.key}
			if tc.moved {
				steps = []string{"implementer", "tester", "critic:" + tc.key}
			}
			give(2, "Build and review the updated change.", steps...)
			reportsAtEntry(t, pool, engine, "impl-again", key, generation, claim.RoleImplementer, "", stepCommitY, 0)
			if tc.moved {
				tester := roleEntryRowOf(t, pool, engine, key, claim.RoleTester)
				testerClaim := claim.Token(treeRoleToken(t, key, claim.RoleTester))
				mustTake(t, "tester pass", applyFacts(t, pool, engine)("tester-pass", intake.HandoffComplete{
					Generation: generation, Issue: key, Role: claim.RoleTester, Claim: testerClaim,
					Verdict: "pass", Commit: stepCommitY, Entry: tester.Entry, HandoffRecord: "test-1", HandoffVersion: 1,
				}))
			}
			second := roleEntryRowOf(t, pool, engine, key, "critic")
			own := tc.key == "one"
			if got := strings.Contains(second.EntryTask, reviewround.CommitSentence(stepCommitX)); got != own {
				t.Fatalf("the critic's next task = %q, own history = %t, want %t", second.EntryTask, got, own)
			}
			if tc.moved && !own && !strings.HasSuffix(second.EntryTask, reviewround.AnotherAgentsSentence(stepCommitX)) {
				t.Fatalf("the new agent's task names no earlier agent's review: %s", second.EntryTask)
			}
			if (second.ReviewedHead != "") != own {
				t.Fatalf("the new entry's reviewed head = %q, want history only for the same agent", second.ReviewedHead)
			}
			if tc.moved {
				if !own {
					reportsAtEntry(t, pool, engine, "critic-two-fail", key, generation, "critic", "fail", stepCommitY, second.Entry)
				}
				mustTake(t, "stop before the third version", applyFacts(t, pool, engine)("stop-again", ownersStop(t, root, "a")))
				third := ownersPlan(t, key, generation, 3, givenTask(t, "Review in a replacement task.", "implementer", "critic:one"))
				third.Plan.Tasks[0].ID = "b"
				third.Plan.Roles = []plan.PlanRole{{Name: "critic", Type: plan.TypeReview, Prompt: "Review the change."}}
				mustTake(t, "the replacement task", applyFacts(t, pool, engine)(planID(key, generation, 3), third))
				reportsAtEntry(t, pool, engine, "impl-third", key, generation, claim.RoleImplementer, "", stepCommitY, 0)
				returned := roleEntryRowOf(t, pool, engine, key, "critic")
				if returned.StepTask != "b" || returned.ReviewedHead != "" || len(returned.Reviews) != 0 ||
					strings.Contains(returned.EntryTask, reviewround.CommitLabel) ||
					strings.Contains(returned.EntryTask, reviewround.AnotherAgentsSentence(stepCommitX)) ||
					strings.Contains(returned.EntryTask, reviewround.AnotherAgentsSentence(stepCommitY)) {
					t.Fatalf("the replacement task inherited review history from task a: %+v", returned)
				}
			}
		})
	}
}

// A reviewer's legacy reviewed head with no historical provenance stays uncredited
// (reviewround: "such a head stays uncredited"): after the agent key changes, the row keeps it
// only for the agent whose run left it, and no reviewer's task names it.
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
			seedClaimSession(t, pool, reviewClaim, "ses-reviewer")
			applyRefusingNothing(t, pool, engine, reviewAt(t, pool, 1, "changes_requested", stepCommitX, reviewTestedAt))
			first := rowNowOf(t, pool, root.Key, claim.RoleReviewer)
			previous := roleEntryOf(t, pool, engine, root.Key, claim.RoleReviewer)
			seedLegacyReviewEnd(t, pool, previous, stepCommitX, "ses-reviewer")
			if got := first.Reviews[previous.Claim]; first.ReviewedHead != stepCommitX || got.Head != stepCommitX || got.Entry != previous.Entry.Entry {
				t.Fatalf("the first review did not retain its run's owner and original entry: %+v, run %+v", first, previous)
			}
			if _, err := pool.Exec(t.Context(), "update phases set claim = '', entry = $2, reviewed_heads = '{}'::jsonb where issue = $1 and role = 'reviewer'", root.Key, previous.Entry.Entry); err != nil {
				t.Fatal(err)
			}
			mustTake(t, "stop", applyFacts(t, pool, engine)("stop", ownersStop(t, root, "a")))
			give(2, agent, "Build and review the updated change.")
			reportsAtEntry(t, pool, engine, "impl-two", root.Key, root.Generation, claim.RoleImplementer, "", stepCommitY, 0)
			next := roleEntryRowOf(t, pool, engine, root.Key, claim.RoleReviewer)
			want := ""
			if agent == "one" {
				want = stepCommitX
			}
			if next.ReviewedHead != want || !strings.HasSuffix(next.EntryTask, reviewround.RoundSentence("")) {
				t.Fatalf("the next reviewer inherited or lost another agent's history: %+v, want the row holding %q and the task naming no commit", next, want)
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
	stored := &record.StoredPlan{Steps: map[string][]record.PlanStep{"a": steps},
		Roles: []record.PlanRole{{Role: "critic", Type: plan.TypeReview}, {Role: "auditor", Type: plan.TypeReview}}}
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
				walk := Walk{Stored: true, Task: "a", Steps: steps, Roles: stored.Roles, Place: record.TaskPlace{Kind: record.PlaceStep, Position: tc.place}}
				engine := returnEngine()
				s := TaskScope{issue: issue, walk: walk, plan: stored}
				row, err := engine.stepRunRow(t.Context(), nil, s, rows, nil, recordtest.RowNow(rows, nil, issue.Key, tc.role), tc.role, token)
				if err != nil {
					t.Fatal(err)
				}
				row.Claim = token
				wantOwn, wantOther := "", tc.head
				if hasOwn {
					wantOwn, wantOther = tc.head, ""
				}
				other, err := otherReviewForRound(t.Context(), nil, nil, issue, phase.Step, stored, rows, row)
				if err != nil {
					t.Fatal(err)
				}
				if row.ReviewedHead != wantOwn || other != wantOther {
					t.Fatalf("own head %q, other head %q; want %q, %q", row.ReviewedHead, other, wantOwn, wantOther)
				}
				task := namingTheReviewRound("Review.", tc.role, phase.Step, stored, row, other)
				if strings.Contains(task, tc.otherHead) {
					t.Fatalf("the task received another role's review: %s", task)
				}
			})
		}
	}
}
