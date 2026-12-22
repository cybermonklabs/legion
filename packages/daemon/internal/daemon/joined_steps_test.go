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
		reportJoined(r, tester, "test", first, "fail", nil)
		joinedReturns(r, stepplan.DefaultTask, 0, "first round: before the second report")
		requestJoinedChanges(r, reviewer, first, "Review found a missing validation step.")

		implementer := joinedNext(r, stepplan.DefaultTask, phase.Implementing, "first round: return to the implementer")
		joinedReturns(r, stepplan.DefaultTask, 1, "first round: after both reports")
		joinedMoveCounts(r, stepplan.DefaultTask, 1, 0)
		joinedPromptHolds(t, implementer.step, "written by "+tester.agent.session, "Review found a missing validation step.")
		joinedStarts(r, stepplan.DefaultTask, 4, 1, "first round: review ran once")

		r.implement(implementer.agent, implementer.step)
		second := r.lasts[stepplan.DefaultTask]
		if second == first {
			t.Fatalf("second implementation left the first round's head %s", first)
		}
		tester, reviewer = joinedPair(r, stepplan.DefaultTask, second, "second round: tester and reviewer to start before either reports")
		reportJoined(r, tester, "test", second, "pass", nil)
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

	t.Run("return-to-planner", func(t *testing.T) {
		r := newTasksRig(t, false)
		r.givePlan("planner", "implementer", "tester+reviewer")
		r.openGate(phase.Planning)
		joinedPlanAndImplement(r, "a")
		head := r.lasts["a"]
		tester, reviewer := joinedPair(r, "a", head, "planner return round: tester and reviewer to start before either reports")
		planner := 1
		reportJoined(r, tester, "test", head, "fail", &planner)
		joinedReturns(r, "a", 0, "planner return: before the reviewer reports")
		requestJoinedChanges(r, reviewer, head, "Review found a gap in the plan.")
		returned := joinedNext(r, "a", phase.Planning, "return to the planner's step after both reports")
		if returned.step.place != planner {
			t.Fatalf("task returned to step %d, want planner step %d", returned.step.place, planner)
		}
		joinedReturns(r, "a", 1, "planner return: after both reports")
		joinedPromptHolds(t, returned.step, "written by "+tester.agent.session, "Review found a gap in the plan.")
	})

	t.Run("tester-only-return", func(t *testing.T) {
		r := newTasksRig(t, false)
		r.openGate(phase.Planning)
		joinedPlanAndImplement(r, stepplan.DefaultTask)
		head := r.lasts[stepplan.DefaultTask]
		tester, reviewer := joinedPair(r, stepplan.DefaultTask, head, "tester-only failure")
		reportJoined(r, tester, "test", head, "fail", nil)
		r.approveAt(reviewer.agent, r.openPullOf(reviewer.step.branch), head)
		reviewer.agent.endTurn()
		joinedNext(r, stepplan.DefaultTask, phase.Implementing, "tester-only return")
		joinedReturns(r, stepplan.DefaultTask, 1, "tester-only return")
		joinedMoveCounts(r, stepplan.DefaultTask, 0, 1)
	})

	t.Run("two-steps-of-one-key-run-in-turn", func(t *testing.T) {
		r := newTasksRig(t, false)
		r.givePlan("implementer", "tester:k+reviewer:k")
		r.openGate(phase.Implementing)
		implementer := joinedNext(r, "a", phase.Implementing, "task a's first implementation")
		r.implement(implementer.agent, implementer.step)
		head := r.lasts["a"]
		tester := joinedNext(r, "a", phase.Testing, "key k's testing step")
		joinedPromptHolds(t, tester.step, head)
		joinedStarts(r, "a", 3, 0, "key k's review started while key k was still testing")
		reportJoined(r, tester, "test", head, "pass", nil)
		joinedReturns(r, "a", 0, "key k: before the reviewer reports")
		reviewer := joinedNext(r, "a", phase.Reviewing, "key k's review after testing ended")
		joinedPromptHolds(t, reviewer.step, head)
		requestJoinedChanges(r, reviewer, head, "The tests pass, but the change drops a caller.")
		returned := joinedNext(r, "a", phase.Implementing, "key k's return after both steps reported")
		joinedReturns(r, "a", 1, "key k: after both reports")
		joinedMoveCounts(r, "a", 1, 0)
		joinedPromptHolds(t, returned.step, "The tests pass, but the change drops a caller.")
	})
}

type joinedMember struct {
	agent *stepClaimant
	step  taskStep
}

func joinedPlanAndImplement(r *tasksRig, task string) {
	r.t.Helper()
	planner := joinedNext(r, task, phase.Planning, "the planner's step")
	reportJoined(r, planner, "plan", "", "", nil)
	implementer := joinedNext(r, task, phase.Implementing, "the implementer's step")
	if task == stepplan.DefaultTask {
		joinedStarts(r, task, 3, 0, "tester started before the implementer passed")
		joinedStarts(r, task, 4, 0, "reviewer started before the implementer passed")
	}
	r.implement(implementer.agent, implementer.step)
}

func joinedNext(r *tasksRig, task string, at phase.Phase, what string) joinedMember {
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
			return joinedMember{agent, step}
		}
	}
}

func joinedPair(r *tasksRig, task, head, what string) (tester, reviewer joinedMember) {
	r.t.Helper()
	for range 2 {
		agent, step := r.nextStep(what)
		joinedPromptHolds(r.t, step, head)
		switch {
		case step.task == task && step.phase == string(phase.Testing) && tester.agent == nil:
			tester = joinedMember{agent, step}
		case step.task == task && step.phase == string(phase.Reviewing) && reviewer.agent == nil:
			reviewer = joinedMember{agent, step}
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

func reportJoined(r *tasksRig, run joinedMember, word, head, verdict string, returnTo *int) {
	r.t.Helper()
	req := api.HandoffCompleteRequest{Summary: fmt.Sprintf("%s reported %s", run.agent.session, word),
		Report: r.report(run.agent.session, word), Commit: head, Verdict: verdict, ReturnTo: returnTo}
	if status, body := r.complete(run.agent, req); status != http.StatusOK {
		r.t.Fatalf("task %s at %s: completion = %d %s, want 200", run.step.task, run.step.phase, status, body)
	}
	run.agent.endTurn()
}

func requestJoinedChanges(r *tasksRig, run joinedMember, head, body string) {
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

func joinedMoveCounts(r *tasksRig, task string, review, test int) {
	r.t.Helper()
	var counts map[string]int
	if err := r.st.Pool().QueryRow(r.t.Context(), `select backward_moves from plan_tasks where issue = $1 and generation = 1 and task = $2`, r.key, task).Scan(&counts); err != nil {
		r.t.Fatalf("read backward moves of task %s: %v", task, err)
	}
	if counts["reviewing-implementing"] != review || counts["testing-implementing"] != test {
		r.t.Errorf("task %s recorded backward moves %v, want reviewing-implementing=%d, testing-implementing=%d", task, counts, review, test)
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
