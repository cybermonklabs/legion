package daemon

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/phase"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestJoinedTestAndReviewRunTogether(t *testing.T) {
	t.Parallel()
	t.Run("default-steps", func(t *testing.T) {
		r := newTasksRig(t, false)
		r.openGate(phase.Planning)
		joinedPlanAndImplement(r, stepplan.DefaultTask)
		first := r.lasts[stepplan.DefaultTask]
		tester, reviewer := joinedPair(r, stepplan.DefaultTask, first, "first round: tester and reviewer to start before either reports")
		joinedReport(r, tester, "test", first, "fail", nil)
		joinedReturns(r, stepplan.DefaultTask, 0, "first round: before the second report")
		requestJoinedChanges(r, reviewer, first, "Review found a missing validation step.")

		implementer := joinedNext(r, stepplan.DefaultTask, phase.Implementing, "first round: return to the implementer")
		joinedReturns(r, stepplan.DefaultTask, 1, "first round: after both reports")
		joinedPromptHolds(t, implementer.step, "written by "+tester.agent.session, "Review found a missing validation step.")
		joinedStarts(r, stepplan.DefaultTask, 4, 1, "first round: review ran once")

		r.implement(implementer.agent, implementer.step)
		second := r.lasts[stepplan.DefaultTask]
		if second == first {
			t.Fatalf("second implementation left the first round's head %s", first)
		}
		tester, reviewer = joinedPair(r, stepplan.DefaultTask, second, "second round: tester and reviewer to start before either reports")
		joinedReport(r, tester, "test", second, "pass", nil)
		joinedStarts(r, stepplan.DefaultTask, 5, 0, "acceptance started before the reviewer approved")
		r.approveAt(reviewer.agent, r.openPullOf(reviewer.step.branch), second)
		reviewer.agent.endTurn()
		r.waitPhase(phase.Accepting)
		joinedStarts(r, stepplan.DefaultTask, 5, 1, "acceptance after the reviewer approved")
		notice := r.waitArchitectNotices(r.key, string(record.OwnerStepNotice), 1)[0]
		if !strings.Contains(notice.Payload, second) {
			t.Fatalf("acceptance told the owner %q, want the head %s that both steps passed", notice.Payload, second)
		}
	})

	t.Run("reviewer-needed-by-two-tasks", func(t *testing.T) {
		r := newTasksRig(t, false)
		r.giveTasksPlan(tasksPlan{order: []string{"a", "b"}, steps: map[string]string{
			"a": "implementer tester+reviewer:r acceptance:owner",
			"b": "implementer reviewer:r",
		}})
		r.openGate(phase.Implementing)
		starts := r.takeStarts("a", "b")
		b, _ := taskStepOf(starts["b"].prompt)
		r.implement(starts["b"].agent, b)
		busy := joinedNext(r, "b", phase.Reviewing, "task b's review before task a's implementation passes")
		busySession := busy.agent.session
		joinedPromptHolds(t, busy.step, r.lasts["b"])

		a, _ := taskStepOf(starts["a"].prompt)
		r.implement(starts["a"].agent, a)
		head := r.lasts["a"]
		tester := joinedNext(r, "a", phase.Testing, "task a's tester while its reviewer works on task b")
		joinedPromptHolds(t, tester.step, head)
		joinedStarts(r, "a", 3, 0, "task a's reviewer started while reviewing task b")
		joinedReport(r, tester, "test", head, "pass", nil)
		joinedReturns(r, "a", 0, "task a: before its reviewer reports")
		joinedStarts(r, "a", 3, 0, "task a's tester released the reviewer before task b's review ended")

		r.review(busy.agent, busy.step)
		reviewer := joinedNext(r, "a", phase.Reviewing, "task a's review after task b's reviewer ended")
		if reviewer.agent.session != busySession {
			t.Fatalf("reviewer:r used session %s for task b and %s for task a", busySession, reviewer.agent.session)
		}
		joinedPromptHolds(t, reviewer.step, head)
		requestJoinedChanges(r, reviewer, head, "Task a needs a more precise error.")
		returned := joinedNext(r, "a", phase.Implementing, "task a's return after its tester passed and its reviewer requested changes")
		joinedReturns(r, "a", 1, "task a: after both reports")
		joinedPromptHolds(t, returned.step, "Task a needs a more precise error.")
	})

	t.Run("ci-fix-during-testing", joinedCIFixDuringTesting)

	t.Run("return-to-planner", func(t *testing.T) {
		r := newTasksRig(t, false)
		r.givePlan("planner", "implementer", "tester+reviewer")
		r.openGate(phase.Planning)
		joinedPlanAndImplement(r, "a")
		head := r.lasts["a"]
		tester, reviewer := joinedPair(r, "a", head, "planner return round: tester and reviewer to start before either reports")
		planner := 1
		joinedReport(r, tester, "test", head, "fail", &planner)
		joinedReturns(r, "a", 0, "planner return: before the reviewer reports")
		requestJoinedChanges(r, reviewer, head, "Review found a gap in the plan.")
		returned := joinedNext(r, "a", phase.Planning, "return to the planner's step after both reports")
		if returned.step.place != planner {
			t.Fatalf("task returned to step %d, want planner step %d", returned.step.place, planner)
		}
		joinedReturns(r, "a", 1, "planner return: after both reports")
		joinedPromptHolds(t, returned.step, "written by "+tester.agent.session, "Review found a gap in the plan.")
	})

	t.Run("two-steps-in-session-k", func(t *testing.T) {
		r := newTasksRig(t, false)
		r.givePlan("implementer", "tester:k+reviewer:k")
		r.openGate(phase.Implementing)
		implementer := joinedNext(r, "a", phase.Implementing, "task a's first implementation")
		r.implement(implementer.agent, implementer.step)
		head := r.lasts["a"]
		tester := joinedNext(r, "a", phase.Testing, "key k's testing step")
		testerSession := tester.agent.session
		joinedPromptHolds(t, tester.step, head)
		joinedStarts(r, "a", 3, 0, "key k's review started while key k was still testing")
		joinedReport(r, tester, "test", head, "pass", nil)
		joinedReturns(r, "a", 0, "key k: before the reviewer reports")
		reviewer := joinedNext(r, "a", phase.Reviewing, "key k's review after testing ended")
		if reviewer.agent.session != testerSession {
			t.Fatalf("key k tested in session %s and reviewed in session %s; want one session", testerSession, reviewer.agent.session)
		}
		joinedPromptHolds(t, reviewer.step, head)
		requestJoinedChanges(r, reviewer, head, "The tests pass, but the change drops a caller.")
		returned := joinedNext(r, "a", phase.Implementing, "key k's return after both steps reported")
		joinedReturns(r, "a", 1, "key k: after both reports")
		joinedPromptHolds(t, returned.step, "The tests pass, but the change drops a caller.")
	})
}

type joinedRun struct {
	agent *stepClaimant
	step  taskStep
}

func joinedPlanAndImplement(r *tasksRig, task string) {
	r.t.Helper()
	planner := joinedNext(r, task, phase.Planning, "the planner's step")
	joinedReport(r, planner, "plan", "", "", nil)
	implementer := joinedNext(r, task, phase.Implementing, "the implementer's step")
	if task == stepplan.DefaultTask {
		joinedStarts(r, task, 3, 0, "tester started before the implementer passed")
		joinedStarts(r, task, 4, 0, "reviewer started before the implementer passed")
	}
	r.implement(implementer.agent, implementer.step)
}

func joinedNext(r *tasksRig, task string, at phase.Phase, what string) joinedRun {
	r.t.Helper()
	var held []takenPrompt
	for {
		agent, prompt := r.nextPrompt(what)
		step, isStep := taskStepOf(prompt)
		switch {
		case !isStep:
			r.passOver(agent, prompt)
		case step.task != task:
			held = append(held, takenPrompt{agent: agent, prompt: prompt})
		case step.phase != string(at):
			r.t.Fatalf("%s: task %s started at %s, want %s", what, task, step.phase, at)
		default:
			r.queue = append(held, r.queue...)
			r.take(agent, prompt, step)
			return joinedRun{agent, step}
		}
	}
}

func joinedPair(r *tasksRig, task, head, what string) (tester, reviewer joinedRun) {
	r.t.Helper()
	for range 2 {
		agent, step := r.nextStep(what)
		joinedPromptHolds(r.t, step, head)
		switch {
		case step.task == task && step.phase == string(phase.Testing) && tester.agent == nil:
			tester = joinedRun{agent, step}
		case step.task == task && step.phase == string(phase.Reviewing) && reviewer.agent == nil:
			reviewer = joinedRun{agent, step}
		default:
			r.t.Fatalf("%s: unexpected start of task %s at %s", what, step.task, step.phase)
		}
	}
	return tester, reviewer
}

func joinedPromptHolds(t *testing.T, step taskStep, want ...string) {
	t.Helper()
	for _, text := range want {
		if text == "" || !strings.Contains(step.text, text) {
			t.Fatalf("task %s at %s did not name %q in its prompt:\n%s", step.task, step.phase, text, step.text)
		}
	}
}

func joinedReport(r *tasksRig, run joinedRun, word, head, verdict string, returnTo *int) {
	r.t.Helper()
	req := api.HandoffCompleteRequest{Summary: fmt.Sprintf("%s reported %s", run.agent.session, word),
		Report: r.report(run.agent.session, word), Commit: head, Verdict: verdict, ReturnTo: returnTo}
	if status, body := r.complete(run.agent, req); status != http.StatusOK {
		r.t.Fatalf("task %s at %s: completion = %d %s, want 200", run.step.task, run.step.phase, status, body)
	}
	run.agent.endTurn()
}

func requestJoinedChanges(r *tasksRig, run joinedRun, head, body string) {
	r.t.Helper()
	number := r.openPullOf(run.step.branch)
	submitted := r.d.submitReview(api.ReviewSubmitRequest{GrantID: run.agent.grant(), Event: record.ReviewRequestChanges,
		Body: body, PullRequest: &api.ReviewPullRequest{Repo: liveRepo, Number: number}})
	if submitted.Head != head {
		r.t.Fatalf("task %s's reviewer requested changes to %s, want %s", run.step.task, submitted.Head, head)
	}
	run.agent.endTurn()
}

func joinedReturns(r *tasksRig, task string, want int, boundary string) {
	r.t.Helper()
	var count int
	if err := r.st.Pool().QueryRow(r.t.Context(), `select pass from plan_tasks where issue = $1 and generation = 1 and task = $2`, r.key, task).Scan(&count); err != nil {
		r.t.Fatalf("read returns of task %s: %v", task, err)
	}
	if count != want {
		r.t.Fatalf("%s: task %s recorded %d returns, want %d", boundary, task, count, want)
	}
}

func joinedStarts(r *tasksRig, task string, place, want int, boundary string) {
	r.t.Helper()
	var count int
	if err := r.st.Pool().QueryRow(r.t.Context(), `select count(*) from step_starts where issue = $1 and generation = 1 and task = $2 and place = $3`, r.key, task, place).Scan(&count); err != nil {
		r.t.Fatalf("read starts of task %s step %d: %v", task, place, err)
	}
	if count != want {
		r.t.Fatalf("%s: task %s recorded %d starts of step %d, want %d", boundary, task, count, place, want)
	}
}
