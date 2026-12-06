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
// must know which one went round. A run with no plan rows has no task to name, and its notice and
// prompts name none (the twin below).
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
		" which the implementer records on the issue and closes with one final patch. " + stalledWorkWords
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

// The twin: an issue with no plan rows names no task in its notice, its prompts or its messages on
// the issue.
func TestAnIssueWithNoPlanRowsNamesNoTaskInItsCapNoticeOrHookPrompt(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := workBackEngine(3, Hook{Name: "work-back", On: HookEventWorkBack, Every: 1,
		Roles: []claim.Role{claim.RoleImplementer}, Prompt: saySoFar})
	seedWorkBackIssue(t, pool, headOne)
	for _, round := range []string{"1", "2", "3"} {
		reviewerRequestsChanges(t, pool, engine, round, headOne)
	}

	// The cap prompts the three agents and says so, naming no task: on a run with no plan rows the
	// cap's sentence names none, as the message's task sentence names none (capPrompted,
	// taskSentence).
	want := "Issue reached review_round_cap=3: 3 rounds counted, 0 conflict rounds not counted." +
		" Legion prompted the implementer, the tester and the reviewer to agree on one list of every finding still open," +
		" which the implementer records on the issue and closes with one final patch."
	blocked := noticesOf(t, pool, "LEGION-208", "pr-blocked")
	if len(blocked) != 1 || blocked[0].Reason != want+" "+stalledWorkWords {
		t.Fatalf("the pr-blocked notices = %+v, want one whose reason is %q", blocked, want+" "+stalledWorkWords)
	}
	messages, _ := capPosts(t, pool)
	if !sameStrings(messages, []string{want}) {
		t.Fatalf("the cap's messages = %q, want the one message %q", messages, want)
	}
	for _, text := range append(messages, blocked[0].Reason) {
		if strings.Contains(text, "task") {
			t.Fatalf("the cap's text %q names a task, want none: the issue has no plan rows", text)
		}
	}
	prompts := hookPrompts(t, pool)
	if len(prompts) != 3 {
		t.Fatalf("the hook sent %d prompts over three returns, want one at each", len(prompts))
	}
	for _, prompt := range prompts {
		if prompt.Prompt != saySoFar {
			t.Fatalf("the %s's prompt reads %q, want the hook's own text %q", prompt.Role, prompt.Prompt, saySoFar)
		}
	}
	fired := []string{
		"Legion hook work-back fired at 1 moves back: reviewing to implementing. Prompted: implementer.",
		"Legion hook work-back fired at 2 moves back: reviewing to implementing. Prompted: implementer.",
		"Legion hook work-back fired at 3 moves back: reviewing to implementing. Prompted: implementer.",
	}
	if posted := firingMessages(t, pool); !sameStrings(posted, fired) {
		t.Fatalf("the hook's messages = %q, want %q", posted, fired)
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
// ends `Task: a.`: a's counts, said as a's and not b's. An issue with no plan rows posts both
// lines with no task sentence (TestAnIssueWithNoPlanRowsNamesNoTaskInItsCapNoticeOrHookPrompt).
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
