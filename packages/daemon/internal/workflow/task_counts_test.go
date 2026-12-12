package workflow

import (
	"maps"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The returns of a task are counted on that task (record.Store.ReturnCounts), so what the counts
// tell names the task: the architect's notice at review_round_cap and each prompt a work-back hook
// sends start `task <id>: `, since a run with plan rows can hold more than one task and the owner
// must know which one went round. An issue that ran with no plan rows takes the default plan at
// the upgrade; its counts still tell and prompt without gating the work (the twin below).
//
// The fault this holds: a notice or a prompt that names no task, which with two tasks at one time
// cannot say whose review went round. Its control is taskLabel answering "" for every run, under
// which the notice reads `Issue reached review_round_cap=3: …` and the prompt is the hook's own
// text alone.
func TestTheCapNoticeAndTheHookPromptNameTheTask(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Admitted)
	seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "tester", "reviewer")
	move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	for range 3 {
		move(t, pool, engine, root.Key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
		move(t, pool, engine, root.Key, TriggerTesterPassed, record.TaskPlace{}, record.PhaseRow{})
		reviewRequestsChanges(t, pool, engine, root.Key)
	}
	testsFail(t, pool, engine, root.Key, 2)

	// The notice of the cap names the task before its counts (taskLabel).
	opens := "task a: " + capCounts(3, 3, 0)
	if blocked := noticesOf(t, pool, root.Key, "pr-blocked"); len(blocked) != 1 || !strings.HasPrefix(blocked[0].Reason, opens) {
		t.Fatalf("the pr-blocked notices = %+v, want one whose reason opens with %q", blocked, opens)
	}
	prompts := hookPrompts(t, pool)
	if roles := []string{"implementer", "tester", "reviewer"}; !sameStrings(promptRoles(prompts), roles) {
		t.Fatalf("the hook prompted %v at the 5th return, want %v: a plan of one task prompts each role the hook names, as before", promptRoles(prompts), roles)
	}
	for _, prompt := range prompts {
		if !strings.HasPrefix(prompt.Prompt, "task a: ") || strings.TrimPrefix(prompt.Prompt, "task a: ") == "" {
			t.Fatalf("the %s's prompt reads %q, want `task a: ` before the hook's own text", prompt.Role, prompt.Prompt)
		}
	}
	// The issue's message keeps its fixed start, which a reader of a fleet counts the cap by; how
	// it ends is TestTheIssuesMessagesOfATasksCountsNameTheTask's.
	if messages, _ := capPosts(t, pool); len(messages) != 1 {
		t.Fatalf("the cap's messages = %q, want the one line with its fixed start", messages)
	}
}

// The twin: an issue that ran with no plan rows takes the default plan at the upgrade. Three
// review returns tell the cap once, fire the hook at each return and leave the work running.
func TestAnUpgradedLegacyRunsCapAndHooksKeepTheirCounts(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := workBackEngine(3, Hook{Name: "work-back", On: HookEventWorkBack, Every: 1,
		Roles: []claim.Role{claim.RoleImplementer}, Prompt: saySoFar})
	seedWorkBackIssue(t, pool, headOne)
	for _, round := range []string{"1", "2", "3"} {
		reviewerRequestsChanges(t, pool, engine, round, headOne)
	}

	counts := capCounts(3, 3, 0)
	messages, told := capPosts(t, pool)
	if len(messages) != 1 || !strings.HasPrefix(messages[0], counts) || told != 1 {
		t.Fatalf("the cap posted %q and %d pr-blocked notices, want one message opening with %q and one notice", messages, told, counts)
	}
	blocked := noticesOf(t, pool, "LEGION-208", "pr-blocked")
	if len(blocked) != 1 || blocked[0].Kind != "pr-blocked" || blocked[0].Role != claim.RoleArchitect ||
		blocked[0].Reason != "task default: "+strings.TrimSuffix(messages[0], " Task: default.")+" "+stalledWorkWords {
		t.Fatalf("the pr-blocked notices = %+v, want one to the architect carrying the cap's message %q and then %q", blocked, messages[0], stalledWorkWords)
	}
	prompts := hookPrompts(t, pool)
	if len(prompts) != 3 {
		t.Fatalf("the hook sent %d prompts over three returns, want one at each", len(prompts))
	}
	for i, prompt := range prompts {
		if prompt.Hook != "work-back" || prompt.Role != claim.RoleImplementer || prompt.From != phase.Reviewing ||
			prompt.To != phase.Implementing || prompt.Count != i+1 || len(prompt.Counts) != 1 ||
			prompt.Counts["reviewing-implementing"] != i+1 || prompt.PullRequest != "sjawhar/legion#42" || prompt.Prompt == "" {
			t.Fatalf("the hook's prompt at return %d = %+v, want the implementer prompted with that return's count and pull request", i+1, prompt)
		}
	}
	if posted := firingMessages(t, pool); len(posted) != 3 {
		t.Fatalf("the hook's messages = %q, want one at each of the three returns", posted)
	}
	if got := issueOf(t, pool, engine, "LEGION-208"); got.Phase != phase.Implementing || got.Hold != nil {
		t.Fatalf("after three returns the issue stands in %s with hold %+v, want implementing and no hold", got.Phase, got.Hold)
	}
	if counts := returnCountsOf(t, pool, "LEGION-208"); counts.Pass != 3 || counts.Rounds != 3 {
		t.Fatalf("the upgraded run's counts = %+v, want three returns and three review rounds", counts)
	}
}

// twoTasksAtReview is the plan of tasks a and b, each `implementer reviewer` with agents of its own,
// named on its plan steps (seedTasks; a: implementer-2 and reviewer-2, b: implementer-3 and
// reviewer-3), both running at their review, and c, needing both, waiting. Each step of a and b is
// of its agent's own role, so it starts on the claim of its own agent's name (record.StepRunClaim),
// and neither task's start waits for the other's agent.
func twoTasksAtReview() []planTask {
	return []planTask{
		{id: "a", steps: []string{"implementer:a", "reviewer:ar"}, agents: []claim.Agent{"implementer-2", "reviewer-2"}, state: record.TaskRunning, place: stepPlace(2)},
		{id: "b", steps: []string{"implementer:b", "reviewer:br"}, agents: []claim.Agent{"implementer-3", "reviewer-3"}, state: record.TaskRunning, place: stepPlace(2)},
		{id: "c", steps: []string{"implementer:c"}, agents: []claim.Agent{"impl-c"}, needs: []string{"a", "b"}, state: record.TaskWaiting},
	}
}

// Two tasks of one issue keep their own return counts and hook recipients. Task b returns once
// and task a returns three times before a reaches the review-round cap. Before a's fifth return,
// b starts the role's newest reviewer run: that run must not receive a's hook prompt.
func TestTwoTasksOfOneIssueKeepTheirOwnCounts(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Reviewing)
	seedTasks(t, pool, root.Key, root.Generation, twoTasksAtReview()...)
	seedTaskPRs(t, pool, root.Key, "a")

	taskMoves(t, pool, engine, root.Key, "b", TriggerReviewRejected, changesBody)
	taskMoves(t, pool, engine, root.Key, "a", TriggerReviewRejected, changesBody)
	for range 2 {
		taskMoves(t, pool, engine, root.Key, "a", TriggerImplementationReady, "")
		taskMoves(t, pool, engine, root.Key, "a", TriggerReviewRejected, changesBody)
	}

	tasks := tasksOf(t, pool, engine, root.Key)
	if a := tasks["a"].Counts; a.Rounds != 3 || a.Pass != 3 {
		t.Fatalf("task a counts %d rounds and %d passes, want 3 and 3: its own three returns", a.Rounds, a.Pass)
	}
	if b := tasks["b"].Counts; b.Rounds != 1 || b.Pass != 1 {
		t.Fatalf("task b counts %d rounds and %d passes, want 1 and 1: its own one return", b.Rounds, b.Pass)
	}
	if notices := noticesOf(t, pool, root.Key, "pr-blocked"); len(notices) != 1 ||
		!strings.HasPrefix(notices[0].Reason, "task a: ") ||
		!strings.Contains(notices[0].Reason, "review_round_cap=3:") ||
		!strings.Contains(notices[0].Reason, " 3 rounds counted,") {
		t.Fatalf("the pr-blocked notices of %s = %+v, want one cap=3 notice naming task a and its 3 counted rounds, and no notice for b", root.Key, notices)
	}

	// A role-wide lookup would select b's reviewer, whose start raised the highest entry.
	taskMoves(t, pool, engine, root.Key, "a", TriggerImplementationReady, "")
	taskMoves(t, pool, engine, root.Key, "a", TriggerReviewRejected, changesBody)
	taskMoves(t, pool, engine, root.Key, "a", TriggerImplementationReady, "")
	taskMoves(t, pool, engine, root.Key, "b", TriggerImplementationReady, "")
	if run := entryOf(t, pool, root.Key, claim.RoleReviewer); run.Ref.Place().Task != "b" {
		t.Fatalf("the reviewer's newest run is of task %q before a's fifth return, want b's: the case's premise", run.Ref.Place().Task)
	}
	taskMoves(t, pool, engine, root.Key, "a", TriggerReviewRejected, changesBody)

	prompted := map[claim.Role]claim.Token{}
	for _, prompt := range hookPrompts(t, pool) {
		if !strings.HasPrefix(prompt.Prompt, "task a: ") {
			t.Fatalf("the hook prompt %+v names no task a: want each prompt of a's fifth return to name task a", prompt)
		}
		if _, twice := prompted[prompt.Role]; twice {
			t.Fatalf("the hook prompted the %s twice: %+v", prompt.Role, hookPrompts(t, pool))
		}
		prompted[prompt.Role] = prompt.Claim
	}
	want := map[claim.Role]claim.Token{
		claim.RoleImplementer: agentClaim(t, root.Key, "implementer-2"),
		claim.RoleReviewer:    agentClaim(t, root.Key, "reviewer-2"),
	}
	if !maps.Equal(prompted, want) {
		t.Fatalf("the hook prompted %v at a's fifth return, want a's implementer and a's reviewer alone: %v", prompted, want)
	}
	notices := noticesOf(t, pool, root.Key, "pr-blocked")
	rounds := []int{3, 4, 5}
	if len(notices) != len(rounds) {
		t.Fatalf("the pr-blocked notices of %s = %+v, want one for each of task a's counted rounds %v and none for b", root.Key, notices, rounds)
	}
	for i, counted := range rounds {
		opens := "task a: " + capCounts(3, counted, 0)
		if notices[i].Role != claim.RoleArchitect || !strings.HasPrefix(notices[i].Reason, opens) {
			t.Fatalf("the pr-blocked notice %d of %s = %+v, want the architect's notice opening with %q", i+1, root.Key, notices[i], opens)
		}
	}
}

// The messages a task's counts post on the issue name that task too: of tasks a and b, each
// `implementer reviewer` with agents of their own, both at their review, b's review requests
// changes once and a's five times, so a reaches review_round_cap at its third round, and its fifth
// return fires the hook a deployment runs that names none (config.DefaultHooks). The cap's message
// and the firing's message keep the fixed start a reader of a fleet greps them out by, and each
// ends `Task: a.`: a's counts, said as a's and not b's.
//
// The fault it catches is a message that tells the count of one task of several as the issue's,
// so its reader cannot say whose rounds or returns they were (its control: the task's sentence
// left off each message).
func TestTheIssuesMessagesOfATasksCountsNameTheTask(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Reviewing)
	seedTasks(t, pool, root.Key, root.Generation, twoTasksAtReview()...)

	taskMoves(t, pool, engine, root.Key, "b", TriggerReviewRejected, changesBody)
	taskMoves(t, pool, engine, root.Key, "a", TriggerReviewRejected, changesBody)
	for range 4 {
		taskMoves(t, pool, engine, root.Key, "a", TriggerImplementationReady, "")
		taskMoves(t, pool, engine, root.Key, "a", TriggerReviewRejected, changesBody)
	}

	// The cap's message names a's own agents by their stored claims and ends naming task a.
	capStart := capCounts(3, 3, 0)
	if messages, _ := capPosts(t, pool); len(messages) != 1 || !strings.HasPrefix(messages[0], capStart) ||
		!strings.Contains(messages[0], " prompted the implementer-2 and the reviewer-2 of task a ") ||
		!strings.HasSuffix(messages[0], " Task: a.") {
		t.Fatalf("the cap's messages on %s = %q, want one message that starts %q, names a's implementer-2 and reviewer-2 as prompted and ends %q",
			root.Key, messages, capStart, " Task: a.")
	}
	fired := "Legion hook work-back fired at 5 moves back: reviewing to implementing. Prompted: implementer, reviewer. Task: a."
	if posted := firingMessages(t, pool); !sameStrings(posted, []string{fired}) {
		t.Fatalf("the hook's messages on %s = %q, want the one message %q, naming task a", root.Key, posted, fired)
	}
}
