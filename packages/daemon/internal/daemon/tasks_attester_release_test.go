package daemon

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// These walks use the running daemon's registration, worker stream and completion routes. The
// shared-key walk must fail if settle stops releasing a returned input's blocking attester; the two
// other walks must still pass with that release disabled.
func TestTheSharedKeyTesterOfAReturnedInputIsReleased(t *testing.T) {
	t.Parallel()
	walkAttesterRelease(t, "k", false)
}

func TestTheSeparateKeyTesterOfAReturnedInputKeepsItsRun(t *testing.T) {
	t.Parallel()
	walkAttesterRelease(t, "free", false)
}

func TestTheSharedKeyTesterOfAnotherInputKeepsItsRun(t *testing.T) {
	t.Parallel()
	walkAttesterRelease(t, "k", true)
}

func walkAttesterRelease(t *testing.T, implementerKey string, otherInput bool) {
	t.Helper()
	r := newTasksRig(t, false)
	p := tasksPlan{
		order: []string{"u", "w", "x", "z"},
		needs: map[string][]string{"w": {"u"}, "x": {"u"}, "z": {"w", "x"}},
		steps: map[string]string{"u": "implementer:" + implementerKey, "w": "tester:k", "x": "reviewer:y", "z": "reviewer:z"},
	}
	if otherInput {
		p.order = []string{"u", "v", "w", "x", "z"}
		p.steps["v"] = "implementer:kv"
		p.needs["w"] = []string{"v"}
	}
	r.giveTasksPlan(p)
	r.openGate(phase.Implementing)
	initial := []string{"u"}
	if otherInput {
		initial = append(initial, "v")
	}
	starts := r.takeStarts(initial...)
	for _, id := range initial {
		step, _ := taskStepOf(starts[id].prompt)
		r.workStep(starts[id].agent, step)
	}
	oldHead := r.lasts["u"]
	attesters := r.takeStarts("w", "x")
	tester, reviewer := attesters["w"].agent, attesters["x"].agent
	wStep, _ := taskStepOf(attesters["w"].prompt)
	xStep, _ := taskStepOf(attesters["x"].prompt)
	var uKey, wKey string
	if err := r.st.Pool().QueryRow(context.Background(), `select
		(select agent_key from plan_steps where issue = $1 and task = 'u' and position = 1),
		(select agent_key from plan_steps where issue = $1 and task = 'w' and position = 1)`, r.key).Scan(&uKey, &wKey); err != nil || uKey != implementerKey || wKey != "k" {
		t.Fatalf("registered keys u=%q w=%q (%v), want %q and k", uKey, wKey, err, implementerKey)
	}
	t.Logf("u's implementation claim=%s; w's tester claim=%s; same claim=%t", starts["u"].agent.token, tester.token, starts["u"].agent.token == tester.token)
	before := attesterReleaseSnapshot(t, r)
	if before.wRun != string(record.RunOpen) || before.wStarts != 1 {
		t.Fatalf("w's original tester run is not open: %+v", before)
	}
	if before.uRuns != 1 {
		t.Fatalf("u has %d initial runs, want one", before.uRuns)
	}

	// The person requests changes on x's own pull request; x then reports that u failed.
	xHead := r.repo.Head(t, xStep.branch)
	pr := r.openPullOf(xStep.branch)
	if pr == 0 {
		t.Fatal("x's reviewer started without its pull request")
	}
	r.waitProcessed(r.personReviews(pr, "CHANGES_REQUESTED", xHead))
	failed := api.HandoffCompleteRequest{Summary: "u needs a correction", Commit: xHead, FailedTasks: []string{"u"}}
	failed.Report = r.report(reviewer.session, "review")
	if status, body := r.complete(reviewer, failed); status != http.StatusOK {
		t.Fatalf("x's failed review of u = %d %s, want 200", status, body)
	}
	reviewer.endTurn()

	shared := implementerKey == "k" && !otherInput
	var after releaseSnapshot
	if shared {
		if !testwait.Holds(10*time.Second, 100*time.Millisecond, func() bool {
			after = attesterReleaseSnapshot(t, r)
			return after.wWait == string(record.StepWaitJoin) && after.wRun == string(record.RunEnded)
		}) {
			t.Fatalf("u's returned implementation stalled: w's original run was not released for a join: before=%+v after=%+v", before, after)
		}
		if after.wStarts != before.wStarts || after.joinAttempt != before.joinAttempt+1 || after.queuedJoins != 1 {
			t.Fatalf("w's release did not end the original run and queue exactly one new join: before=%+v after=%+v", before, after)
		}
		// Inspect the implementer's claim while the tester's physical turn is still open.
		// The logical key can select different claims for different roles.
		repairArrived := false
		implementer := starts["u"].agent
		select {
		case prompt := <-implementer.prompts:
			step, ok := taskStepOf(prompt)
			r.queue = append(r.queue, takenPrompt{agent: implementer, prompt: prompt})
			repairArrived = ok && step.task == "u" && step.phase == string(phase.Implementing)
			t.Logf("prompt received on u's claim while w's tester turn was in flight: task=%s phase=%s", step.task, step.phase)
		case <-time.After(2 * time.Second):
			t.Log("no prompt reached u's claim during the two-second observation of w's still-open turn")
		}
		if implementer.token == tester.token && !repairArrived {
			tester.endTurn()
			t.Log("ended w's tester turn before waiting for u's repair prompt on the same claim")
		}
	} else {
		after = attesterReleaseSnapshot(t, r)
		if after.wRun != string(record.RunOpen) || after.wStarts != before.wStarts || after.joinAttempt != before.joinAttempt {
			t.Fatalf("an unrelated tester was released: before=%+v after=%+v", before, after)
		}
		if otherInput {
			if after.uWait != string(record.StepWaitAgent) || after.uRuns != 1 {
				t.Fatalf("u did not wait for k while w tested v: %+v", after)
			}
			r.workStep(tester, wStep)
			assertAttesterPass(t, r, "v", "w", r.repo.Head(t, wStep.branch))
		}
	}

	fixer, fix := r.nextStep("u's returned implementation")
	if fix.task != "u" || fix.phase != string(phase.Implementing) || fixer.token != starts["u"].agent.token || fixer.session != starts["u"].agent.session {
		t.Fatalf("u's repair was not delivered to its original claim and session: %+v, claim=%s session=%s", fix, fixer.token, fixer.session)
	}
	if !shared && !otherInput {
		atStart := attesterReleaseSnapshot(t, r)
		if atStart.wRun != string(record.RunOpen) || atStart.wStarts != before.wStarts || atStart.joinAttempt != before.joinAttempt || atStart.uRuns != 2 {
			t.Fatalf("u did not start on its separate key while w's original run stayed open: %+v", atStart)
		}
	}
	if shared && fixer.token != tester.token {
		tester.mu.Lock()
		inTurn := tester.inTurn
		tester.mu.Unlock()
		if !inTurn {
			t.Fatal("w's physical tester turn ended before u's repair started on the other claim")
		}
		t.Log("u's repair started on its claim while w's tester turn remained in flight on its separate claim")
		tester.endTurn()
	}
	r.workStep(fixer, fix)
	fixed := r.lasts["u"]
	if fixed == oldHead || r.ancestor(fixed, oldHead) {
		t.Fatalf("u did not push a corrected head: old=%s corrected=%s", oldHead, fixed)
	}
	var passed string
	if err := r.st.Pool().QueryRow(context.Background(), `select passed_head from plan_tasks where issue = $1 and task = 'u'`, r.key).Scan(&passed); err != nil || passed != fixed {
		t.Fatalf("u's passed head = %q (%v), want %q", passed, err, fixed)
	}
	if state := r.taskStates()["u"]; state != record.TaskPassed {
		t.Fatalf("u's corrected implementation did not pass: state=%s", state)
	}
	postFix := attesterReleaseSnapshot(t, r)
	if postFix.uRuns != 2 {
		t.Fatalf("u's implementation started %d times, want the original and exactly one repair: %+v", postFix.uRuns, postFix)
	}
	if !shared {
		if !otherInput {
			// Once u passes at a new head, the old read is stale even on a separate key.
			var original string
			err := r.st.Pool().QueryRow(context.Background(), `select run from step_starts
				where issue = $1 and task = 'w' and kind = 'step' and place = 1 and starts = $2`, r.key, before.wStarts).Scan(&original)
			if err != nil || original != string(record.RunEnded) || postFix.joinAttempt != before.joinAttempt+1 {
				t.Fatalf("w's stale run after u passed at a new head = %q (%v), join attempt %d; want it ended at attempt %d", original, err, postFix.joinAttempt, before.joinAttempt+1)
			}
		}
		return
	}

	resumed := r.takeStarts("w")["w"]
	rereader := resumed.agent
	reread, _ := taskStepOf(resumed.prompt)
	if reread.task != "w" || reread.phase != string(phase.Testing) || rereader.token != tester.token || rereader.session != tester.session {
		t.Fatalf("w did not restart its tester on k: %+v, claim=%s session=%s", reread, rereader.token, rereader.session)
	}
	joined := r.repo.Head(t, reread.branch)
	var recordedInput, recordedHead string
	if err := r.st.Pool().QueryRow(context.Background(), `select joined_inputs->>'u', joined_head from plan_tasks where issue = $1 and task = 'w'`, r.key).Scan(&recordedInput, &recordedHead); err != nil || recordedInput != fixed || recordedHead != joined || !r.ancestor(fixed, joined) {
		t.Fatalf("w's corrected join = input %q, head %q (%v), repository head %q, want u=%q", recordedInput, recordedHead, err, joined, fixed)
	}
	r.workStep(rereader, reread)
	assertAttesterPass(t, r, "u", "w", joined)
	if state := r.taskStates()["w"]; state != record.TaskPassed && state != record.TaskDone {
		t.Fatalf("w's corrected report was not taken: state=%s", state)
	}
}

type releaseSnapshot struct {
	wRun, wWait, uWait                       string
	wStarts, uRuns, joinAttempt, queuedJoins int
}

func attesterReleaseSnapshot(t *testing.T, r *tasksRig) releaseSnapshot {
	t.Helper()
	var s releaseSnapshot
	err := r.st.Pool().QueryRow(context.Background(), `select
		(select run from step_starts where issue = $1 and task = 'w' and kind = 'step' and place = 1 order by starts desc limit 1),
		(select starts from step_starts where issue = $1 and task = 'w' and kind = 'step' and place = 1 order by starts desc limit 1),
		(select step_wait from plan_tasks where issue = $1 and task = 'w'),
		(select step_wait from plan_tasks where issue = $1 and task = 'u'),
		(select count(*) from step_starts where issue = $1 and task = 'u' and kind = 'step' and place = 1),
		(select join_attempt from plan_tasks where issue = $1 and task = 'w'),
		(select count(*) from outbox where issue = $1 and kind = 'task_branch' and payload->>'task' = 'w'
			and coalesce((payload->>'readAttestations')::boolean, false) = false
			and (payload->>'attempt')::integer = (select join_attempt from plan_tasks where issue = $1 and task = 'w'))`, r.key).
		Scan(&s.wRun, &s.wStarts, &s.wWait, &s.uWait, &s.uRuns, &s.joinAttempt, &s.queuedJoins)
	if err != nil {
		t.Fatalf("read the daemon's run and join records: %v", err)
	}
	return s
}

func assertAttesterPass(t *testing.T, r *tasksRig, input, attester, head string) {
	t.Helper()
	var count int
	if err := r.st.Pool().QueryRow(context.Background(), `select count(*) from task_attestations
		where issue = $1 and task = $2 and attester = $3 and position = 1 and verdict = 'pass' and read_head = $4`, r.key, input, attester, head).Scan(&count); err != nil || count != 1 {
		t.Fatalf("%s's passing attestation of %s at %s: %d rows (%v), want one", attester, input, head, count, err)
	}
}
