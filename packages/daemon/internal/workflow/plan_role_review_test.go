package workflow

import (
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
// read, as a reviewer does: the plan defines critic, of the type review, and task a is
// `implementer critic`; the critic's first task names no commit, it fails at X, the implementer
// pushes Y, and the critic's second task names X. The type that keeps the commit is the one the
// plan's role block gives the step. The two controls stay in the suite: with the commit and the
// review history the critic's phases row holds cleared between the rounds, the second task names
// none, so the commit comes from that row alone; and with the role of the type testing no commit is
// kept, so the commit follows the role's type.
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
<<<<<<< HEAD
			seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: key, Repo: root.Repo, Number: 42,
				Branch: claim.IssueBranch(key), HeadSHA: stepCommitX, Failing: []string{}})
			reportsAtEntry(t, pool, engine, "impl-1", key, gen, claim.RoleImplementer, "", stepCommitX, 0)
||||||| merged common ancestors
			reportsAtEntry(t, pool, engine, "impl-1", key, gen, claim.RoleImplementer, "", stepCommitW, 0)
=======
			ownPullRequestAt(t, pool, key, stepCommitW)
			reportsAtEntry(t, pool, engine, "impl-1", key, gen, claim.RoleImplementer, "", stepCommitW, 0)
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
			first := roleEntryRowOf(t, pool, engine, key, "critic")
			if first.EntryTask == "" {
				t.Fatalf("the critic's row after the implementer's pass = %+v, want the task of its first start", first)
			}
			if strings.Contains(first.EntryTask, reviewround.CommitLabel) {
				t.Fatalf("the critic's first task = %q, want no %s", first.EntryTask, reviewround.CommitLabel)
			}
			run := taskRoleRun(t, pool, engine, key, "a", "critic")
			mustTake(t, "the critic's first report", complete(t, pool, engine, "fail-1",
				reviewCompletionOfRun(key, run, stepCommitX, "fail")))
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
			ownPullRequestAt(t, pool, key, stepCommitY)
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

<<<<<<< HEAD
// A refused completion cannot replace the reviewed head or change the next review's range.
||||||| merged common ancestors
// A review step of a role of the plan moves the commit its agent read only inside its fences, and
// otherwise leaves the agent's earlier head where it stands, so the step's next task still names
// it: the critic, a role of the plan of the type review, fails at X on its first entry, the
// implementer pushes Y, and the critic completes its second entry at a commit not spelled as a
// head (Y's short form), at entry 0, or with the entry's task taken off its row. The controls stay
// in the suite: a head of the entry that stands moves the commit to Y, and a role of the
// deployment of the same name keeps main's branch, whose completion of entry 0 writes nothing.
=======
// An invalid head or a completion outside the run's entry must not advance its agent's review
// range. A valid head for the current entry is the control.
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
func TestAPlanRolesReviewStepMovesNoCommitOutsideItsFences(t *testing.T) {
	t.Parallel()
	// stepCommitZ is the commit the implementer pushes after the critic's second completion.
	const stepCommitZ = "4444444444444444444444444444444444444444"
	for _, tc := range []struct {
<<<<<<< HEAD
		name       string
		deployment bool
		commit     string
		zero       bool
		taskless   bool
		want       string
		refusal    string
||||||| merged common ancestors
		name       string
		deployment bool
		commit     string
		// zero has the critic's second completion carry entry 0, not the entry its row stands on.
		zero bool
		// taskless takes the entry's task off the critic's row before its second completion.
		taskless bool
		want     string
=======
		name   string
		commit string
		// zero has the critic's second completion carry entry 0, not the entry its row stands on.
		zero bool
		// taskless takes the entry's task off the critic's row before its second completion.
		taskless bool
		want     string
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
	}{
		{name: "a commit not spelled as a head", commit: stepCommitY[:7], refusal: "REVIEW_HEAD_MOVED", want: stepCommitX},
		{name: "a completion of entry 0", commit: stepCommitY, zero: true, refusal: "HANDOFF_STALE_ENTRY", want: stepCommitX},
		{name: "a row that holds no entry's task", commit: stepCommitY, taskless: true, refusal: "VERDICT_CALLER_FORBIDDEN", want: stepCommitX},
		{name: "the control: a head of the entry that stands", commit: stepCommitY, want: stepCommitY},
<<<<<<< HEAD
		{name: "a deployment role cannot complete entry 0 either", deployment: true, commit: stepCommitY, zero: true, refusal: "HANDOFF_STALE_ENTRY", want: stepCommitX},
||||||| merged common ancestors
		{name: "the control: a role of the deployment, a completion of entry 0", deployment: true, commit: stepCommitY, zero: true, want: stepCommitX},
=======
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			engine := returnEngine()
			root := stepRoot(t, pool, phase.Admitted)
			key, gen := root.Key, root.Generation
			given := ownersPlan(t, key, gen, 1, givenTask(t, "Build the widget, then criticise it.", "implementer", "critic"))
			given.Plan.Roles = []plan.PlanRole{{Name: "critic", Type: plan.TypeReview, Prompt: "# Critic\n\nCriticise the change."}}
			mustTake(t, "the plan that defines critic", applyFacts(t, pool, engine)(planID(key, gen, 1), given))

			move(t, pool, engine, key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
<<<<<<< HEAD
			pr := record.PullRequest{State: record.PullRequestOpen, Issue: key, Repo: root.Repo, Number: 42,
				Branch: claim.IssueBranch(key), HeadSHA: stepCommitX, Failing: []string{}}
			seedPR(t, pool, pr)
			reportsAtEntry(t, pool, engine, "impl-1", key, gen, claim.RoleImplementer, "", stepCommitX, 0)
			first := taskRoleRun(t, pool, engine, key, "a", "critic")
			mustTake(t, "the critic's first report", complete(t, pool, engine, "fail-1",
				reviewCompletionOfRun(key, first, stepCommitX, "fail")))
			pr.HeadSHA = stepCommitY
			seedPR(t, pool, pr)
||||||| merged common ancestors
			reportsAtEntry(t, pool, engine, "impl-1", key, gen, claim.RoleImplementer, "", stepCommitW, 0)
			first := roleEntryRowOf(t, pool, engine, key, "critic")
			reportsAtEntry(t, pool, engine, "fail-1", key, gen, "critic", "fail", stepCommitX, first.Entry)
=======
			ownPullRequestAt(t, pool, key, stepCommitW)
			reportsAtEntry(t, pool, engine, "impl-1", key, gen, claim.RoleImplementer, "", stepCommitW, 0)
			first := roleEntryRowOf(t, pool, engine, key, "critic")
			reportsAtEntry(t, pool, engine, "fail-1", key, gen, "critic", "fail", stepCommitX, first.Entry)
			ownPullRequestAt(t, pool, key, stepCommitY)
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
			reportsAtEntry(t, pool, engine, "impl-2", key, gen, claim.RoleImplementer, "", stepCommitY, 0)
			second := roleEntryRowOf(t, pool, engine, key, "critic")
			if second.ReviewedHead != stepCommitX || second.Entry <= first.Entry.Entry {
				t.Fatalf("the critic's second entry is %d holding the commit %q, want an entry above %d holding %s", second.Entry, second.ReviewedHead, first.Entry.Entry, stepCommitX)
			}
			if tc.taskless {
				if _, err := pool.Exec(t.Context(), "update step_starts set entry_task = '' where issue = $1 and generation = $2 and task = 'a' and kind = 'step' and place = 2 and entry = $3", key, int64(gen), second.Entry); err != nil {
					t.Fatalf("take the task off the critic's run: %v", err)
				}
			}
			run := taskRoleRun(t, pool, engine, key, "a", "critic")
			report := reviewCompletionOfRun(key, run, tc.commit, "fail")
			if tc.zero {
				report.Entry = 0
			}
			result := complete(t, pool, engine, "fail-2", report)
			if tc.refusal != "" {
				if refusalCode(result) != tc.refusal {
					t.Fatalf("the critic's completion = %+v, want %s", result, tc.refusal)
				}
				assertPhase(t, pool, phase.Step)
				if row := rowNowOf(t, pool, key, "critic"); row.Completed() || row.Decision != nil {
					t.Fatalf("the refused review recorded a completion or verdict: %+v", row)
				}
				move(t, pool, engine, key, TriggerBackward, stepPlace(1), record.PhaseRow{})
			} else {
				mustTake(t, "completion of the current review", result)
			}

			if head := rowNowOf(t, pool, key, "critic").ReviewedHead; head != tc.want {
				t.Fatalf("the critic's step holds the commit %q after its completion of entry %d at %q, want %q", head, report.Entry, tc.commit, tc.want)
			}

<<<<<<< HEAD
			pr.HeadSHA = stepCommitZ
			seedPR(t, pool, pr)
||||||| merged common ancestors
=======
			ownPullRequestAt(t, pool, key, stepCommitZ)
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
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
// change must not turn the previous agent's review into this agent's own, at either position. A
// new task b, given beside the stopped task a, which then needs it, inherits none of a's reviews.
func TestDistinctReviewAgentsKeepOnlyTheirOwnReviewedCommit(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, key string
		moved     bool
	}{
		{"another agent at a new position", "two", true},
		{"the same agent at a new position", "one", true},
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
			pr := record.PullRequest{State: record.PullRequestOpen, Issue: key, Repo: root.Repo, Number: 42,
				Branch: claim.IssueBranch(key), HeadSHA: stepCommitX, Failing: []string{}}
			seedPR(t, pool, pr)
			move(t, pool, engine, key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
<<<<<<< HEAD
			reportsAtEntry(t, pool, engine, "impl-first", key, generation, claim.RoleImplementer, "", stepCommitX, 0)
			first := taskRoleRun(t, pool, engine, key, "a", "critic")
			mustTake(t, "critic one's completion", complete(t, pool, engine, "critic-one-fail",
				reviewCompletionOfRun(key, first, stepCommitX, "fail")))
||||||| merged common ancestors
			reportsAtEntry(t, pool, engine, "impl-first", key, generation, claim.RoleImplementer, "", stepCommitW, 0)
			first := roleEntryRowOf(t, pool, engine, key, "critic")
			reportsAtEntry(t, pool, engine, "critic-one-fail", key, generation, "critic", "fail", stepCommitX, first.Entry)
=======
			ownPullRequestAt(t, pool, key, stepCommitW)
			reportsAtEntry(t, pool, engine, "impl-first", key, generation, claim.RoleImplementer, "", stepCommitW, 0)
			first := roleEntryRowOf(t, pool, engine, key, "critic")
			reportsAtEntry(t, pool, engine, "critic-one-fail", key, generation, "critic", "fail", stepCommitX, first.Entry)
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
			mustTake(t, "stop", applyFacts(t, pool, engine)("stop", ownersStop(t, root, "a")))
			steps := []string{"implementer", "critic:" + tc.key}
			if tc.moved {
				steps = []string{"implementer", "tester", "critic:" + tc.key}
			}
			give(2, "Build and review the updated change.", steps...)
<<<<<<< HEAD
			pr.HeadSHA = stepCommitY
			seedPR(t, pool, pr)
||||||| merged common ancestors
=======
			ownPullRequestAt(t, pool, key, stepCommitY)
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
			reportsAtEntry(t, pool, engine, "impl-again", key, generation, claim.RoleImplementer, "", stepCommitY, 0)
			if tc.moved {
				tester := roleEntryRowOf(t, pool, engine, key, claim.RoleTester)
				testerClaim := claim.Token(treeRoleToken(t, key, claim.RoleTester))
				mustTake(t, "tester pass", complete(t, pool, engine, "tester-pass", intake.HandoffComplete{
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
					run := taskRoleRun(t, pool, engine, key, "a", "critic")
					mustTake(t, "critic two's completion", complete(t, pool, engine, "critic-two-fail",
						reviewCompletionOfRun(key, run, stepCommitY, "fail")))
				}
				mustTake(t, "stop before the third version", applyFacts(t, pool, engine)("stop-again", ownersStop(t, root, "a")))
				third := ownersPlan(t, key, generation, 3, givenTask(t, "Review in a new task.", "implementer", "critic:one"))
				third.Plan.Tasks[0].ID = "b"
				third.Plan.Tasks = append(third.Plan.Tasks, keyed(t, "a", "", steps, "b"))
				third.Plan.Roles = []plan.PlanRole{{Name: "critic", Type: plan.TypeReview, Prompt: "Review the change."}}
				mustTake(t, "the version that adds task b", applyFacts(t, pool, engine)(planID(key, generation, 3), third))
				// Task b works on its own branch, so its implementer's pass waits for b's own pull
				// request at Y.
				b := tasksOf(t, pool, engine, key)["b"]
				seedPR(t, pool, record.PullRequest{Issue: key, Repo: root.Repo, Number: 43, Branch: b.Branch,
					Base: "main", HeadSHA: stepCommitY, State: record.PullRequestOpen})
				reportsAtEntry(t, pool, engine, "impl-third", key, generation, claim.RoleImplementer, "", stepCommitY, 0)
				returned := roleEntryRowOf(t, pool, engine, key, "critic")
				if returned.StepTask != "b" || returned.ReviewedHead != "" || len(returned.Reviews) != 0 ||
					strings.Contains(returned.EntryTask, reviewround.CommitLabel) ||
					strings.Contains(returned.EntryTask, reviewround.AnotherAgentsSentence(stepCommitX)) ||
					strings.Contains(returned.EntryTask, reviewround.AnotherAgentsSentence(stepCommitY)) {
					t.Fatalf("task b inherited review history from task a: %+v", returned)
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
			previous := taskRoleRun(t, pool, engine, root.Key, "a", claim.RoleReviewer)
			seedClaimSession(t, pool, previous.Claim, "ses-reviewer")
			review := reviewCompletionOfRun(root.Key, previous, stepCommitX, "fail")
			review.Session = "ses-reviewer"
			mustTake(t, "reviewer one's completion", complete(t, pool, engine, "review-one", review))
			first := rowNowOf(t, pool, root.Key, claim.RoleReviewer)
			if got := first.Reviews[previous.Claim]; first.ReviewedHead != stepCommitX || got.Head != stepCommitX || got.Entry != previous.Entry.Entry {
				t.Fatalf("the first review did not retain its run's owner and original entry: %+v, run %+v", first, previous)
			}
			if _, err := pool.Exec(t.Context(), "update phases set claim = '', entry = $2, reviewed_heads = '{}'::jsonb where issue = $1 and role = 'reviewer'", root.Key, previous.Entry.Entry); err != nil {
				t.Fatal(err)
			}
			mustTake(t, "stop", applyFacts(t, pool, engine)("stop", ownersStop(t, root, "a")))
			give(2, agent, "Build and review the updated change.")
			ownPullRequestAt(t, pool, root.Key, stepCommitY)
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
