package workflow

import (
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

	// The cap prompts the agents of task a and says so before the end of its notice (capPrompted).
	want := "task a: Issue reached review_round_cap=3: 3 rounds counted, 0 conflict rounds not counted." +
		" Legion prompted the implementer, the tester and the reviewer of task a to agree on one list of every finding still open," +
		" which the implementer records on the issue and closes with one final patch."
	if blocked := noticesOf(t, pool, root.Key, "pr-blocked"); len(blocked) != 1 || blocked[0].Reason != want {
		t.Fatalf("the pr-blocked notices = %+v, want one whose reason is %q", blocked, want)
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

	blocked := noticesOf(t, pool, "LEGION-208", "pr-blocked")
	if len(blocked) != 1 || blocked[0].Kind != "pr-blocked" || blocked[0].Role != claim.RoleArchitect {
		t.Fatalf("the pr-blocked notices = %+v, want one to the architect", blocked)
	}
	messages, told := capPosts(t, pool)
	if len(messages) != 1 || told != 1 {
		t.Fatalf("the cap posted %q and %d pr-blocked notices, want one of each", messages, told)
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
// named on its plan steps (seedTasks; a: impl-a and rev-x, b: impl-b and reviewer-2), both running
// at their review, and c, needing both, waiting.
func twoTasksAtReview() []planTask {
	return []planTask{
		{id: "a", steps: []string{"implementer:a", "reviewer:ar"}, agents: []claim.Agent{"impl-a", "rev-x"}, state: record.TaskRunning, place: stepPlace(2)},
		{id: "b", steps: []string{"implementer:b", "reviewer:br"}, agents: []claim.Agent{"impl-b", "reviewer-2"}, state: record.TaskRunning, place: stepPlace(2)},
		{id: "c", steps: []string{"implementer:c"}, agents: []claim.Agent{"impl-c"}, needs: []string{"a", "b"}, state: record.TaskWaiting},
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

	// The cap prompts the agents of task a and says so, and the message ends naming the task.
	capped := "Issue reached review_round_cap=3: 3 rounds counted, 0 conflict rounds not counted." +
		" Legion prompted the implementer and the reviewer of task a to agree on one list of every finding still open," +
		" which the implementer records on the issue and closes with one final patch. Task: a."
	if messages, _ := capPosts(t, pool); !sameStrings(messages, []string{capped}) {
		t.Fatalf("the cap's messages on %s = %q, want the one message %q, naming task a", root.Key, messages, capped)
	}
	fired := "Legion hook work-back fired at 5 moves back: reviewing to implementing. Prompted: implementer, reviewer. Task: a."
	if posted := firingMessages(t, pool); !sameStrings(posted, []string{fired}) {
		t.Fatalf("the hook's messages on %s = %q, want the one message %q, naming task a", root.Key, posted, fired)
	}
}
