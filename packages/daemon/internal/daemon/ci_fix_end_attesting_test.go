package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const endCIOnly = `:::check{#k-ci when="before_merge" ci_check="acme-unit" negative_control="A broken unit test fails the job."}
The unit job passes at this head.
:::
`

const endAfterMerge = `
:::check{#k-after when="after_merge" negative_control="No reading from the merged change."}
A person verifies the merged change.
:::
`

func TestVFixEndAttestingRoutes(t *testing.T) {
	t.Run("C_current_failure_wakes_tester_before_return", func(t *testing.T) {
		r, original, tester, step, former, head, number := startCIFixEndC(t)
		const p = "p"
		before := r.dependentStepSnapshot(p)
		defects := r.defectCount()
		r.settleCI(number, head, "failure")
		r.assertDefects(defects)
		r.assertUnchanged(p, before)
		r.awaitTesterWake(tester, endCICheck, head)
		r.assertNoFix("c")

		// The old failure arrives after the new failure, while the same tester can still act.
		r.settleCI(number, former, "failure")
		r.assertTesterWakes(tester, 1, endCICheck)
		r.assertUnchanged(p, before)

		r.failAttestation(tester, head, p, "P's generated rows changed their order")
		fixed := r.returnAndPass(p, original, "P's generated rows changed their order")
		_, again := r.takeStep("c", phase.Testing)
		r.assertJoin(again, fixed, head)
		r.assertPass(p, 1)
		r.assertDefects(defects)
		if again.branch != step.branch {
			t.Fatalf("C's tester returned on %s, want its original branch %s", again.branch, step.branch)
		}
	})

	// This can run on its own even when the base has no current-head wake. It is
	// not a control for that missing wake: the test above supplies the positive case.
	t.Run("C_former_head_alone_is_not_actionable", func(t *testing.T) {
		r, _, tester, _, former, head, number := startCIFixEndC(t)
		before := r.dependentStepSnapshot("p")
		defects := r.defectCount()
		r.settleCI(number, head, "not_completed")
		r.settleCI(number, former, "failure")
		r.assertTesterWakes(tester, 0, endCICheck)
		r.assertUnchanged("p", before)
		r.assertNoFix("c")
		r.assertDefects(defects)
	})

	t.Run("D_failure_during_retro_belongs_to_merger", func(t *testing.T) {
		r := newCIFixEndRig(t)
		r.givePlan("implementer", "tester", "acceptance:owner")
		r.openGate(phase.Implementing)
		implementer, implementation := r.takeStep("a", phase.Implementing)
		r.implement(implementer, implementation)
		tester, testing := r.takeStep("a", phase.Testing)
		head, n := r.pullOf(testing)
		r.settleCI(n, head, "success")
		r.recordTesterResult(tester, head, "pass", "yes")
		r.finishStep(tester, "test", testCompletion(head))
		r.acceptCIFixTask("a")
		retro, retrospection := r.takeStep("a", phase.Retro)
		if retro.token != implementer.token {
			t.Fatalf("retro went to %s, want %s", retro.token, implementer.token)
		}
		before := r.dependentStepSnapshot("a")
		r.settleCI(n, head, "failure")
		r.drainMessages()
		if got := r.d.claim(retro.token).State; got != string(supervise.StateWorking) {
			t.Fatalf("the CI failure interrupted the retro: claim stands in %s", got)
		}
		r.assertUnchanged("a", before)
		r.assertNoFix("a")

		r.retroOf(retro, retrospection)
		merger, merge := r.takeStep("a", phase.Merging)
		// The fake merger chooses to merge. The daemon must still withhold done
		// while the head's failed check counts against closing the issue.
		r.agentMerges(merger, merge, phase.Verifying)
		r.awaitCloseWaitCheck(endCICheck)
		r.assertNoFix("a")
	})

	t.Run("E_single_sink_no_activation_while_merging", func(t *testing.T) {
		r, q := startCIFixEndE(t)
		r.walkCIFixEndE(q, false, false)
	})

	t.Run("E_single_sink_waits_for_merger_reason", func(t *testing.T) {
		r, q := startCIFixEndE(t)
		r.walkCIFixEndE(q, false, true)
	})

	t.Run("E_confirmed_queue_removal_wakes_its_attester", func(t *testing.T) {
		r, _ := startCIFixEndE(t)
		tester, step := r.takeStep("e", phase.Testing)
		head, n := r.testerCleanup(step)
		r.settleCI(n, head, "success")
		r.finishStep(tester, "test", testCompletion(head))
		retro, retrospection := r.takeStep("e", phase.Retro)
		r.retroOf(retro, retrospection)
		_, merge := r.takeStep("e", phase.Merging)
		before := r.dependentStepSnapshot("q")
		r.pullEvent(merge, n, head, "dequeued", map[string]string{"reason": "CI_FAILURE"})
		r.awaitTesterWake(tester, "CI_FAILURE", head)
		r.assertUnchanged("q", before)
		r.assertNoFix("e")
	})

	t.Run("E_independent_merge_leaves_M_done_when_Q_returns", func(t *testing.T) {
		r := newCIFixEndRigWith(t, endCIOnly)
		// E needs M but does not attest it. Register the actual two-merge plan,
		// not a single-sink substitute or a row seeded past the public refusal.
		plan := fmt.Sprintf(`:::plan_task{#m steps="implementer reviewer acceptance:owner" merges="true"}
Write m.txt and merge it separately.
:::

:::plan_task{#q steps="implementer"}
Write q.txt.
:::

:::plan_task{#e steps="tester" merges="true" needs="dispatch://%[1]s/artifact/plan-md#b-q dispatch://%[1]s/artifact/plan-md#b-m" attests="dispatch://%[1]s/artifact/plan-md#b-q"}
Test and merge Q with M already on main.
:::
`, r.key)
		r.giveExplicitCIFixPlan(plan, true, "e", "q")
		r.openGate(phase.Implementing)
		started := r.takeStarts("m", "q")
		m, q := started["m"], started["q"]
		ms, _ := taskStepOf(m.prompt)
		qs, _ := taskStepOf(q.prompt)
		r.implement(m.agent, ms)
		r.implement(q.agent, qs)
		mHead, mNumber := r.pullOf(ms)
		qHead, qNumber := r.pullOf(qs)
		r.settleCI(mNumber, mHead, "success")
		r.settleCI(qNumber, qHead, "success")
		reviewer, review := r.takeStep("m", phase.Reviewing)
		r.review(reviewer, review)
		r.acceptCIFixTask("m")
		mRetro, retrospection := r.takeStep("m", phase.Retro)
		r.retroOf(mRetro, retrospection)
		merger, merge := r.takeStep("m", phase.Merging)
		mMerge := r.agentMerges(merger, merge, "")
		if !r.ancestor(mHead, mMerge) {
			t.Fatalf("M's independent merge %s lacks its passed head %s", mMerge, mHead)
		}
		r.awaitTaskState("m", record.TaskDone)
		r.walkCIFixEndE(q.agent, true, true)
	})

	t.Run("F_revokes_only_N_after_both_inputs_are_done", func(t *testing.T) {
		r := newCIFixEndRigWith(t, endCIOnly+endAfterMerge)
		r.mu.Lock()
		r.requiredCI = true
		r.mu.Unlock()
		r.giveExplicitCIFixPlan(fmt.Sprintf(`:::plan_task{#n steps="implementer" merges="false"}
Write n.txt, the work of task n.
:::

:::plan_task{#o steps="implementer" merges="false"}
Write o.txt, the work of task o.
:::

:::plan_task{#f steps="tester" merges="true" needs="dispatch://%[1]s/artifact/plan-md#b-n dispatch://%[1]s/artifact/plan-md#b-o" attests="dispatch://%[1]s/artifact/plan-md#b-n dispatch://%[1]s/artifact/plan-md#b-o"}
Test and merge the work of N and O.
:::
`, r.key), false, "f", "n", "o")
		r.openGate(phase.Implementing)
		inputs := r.takeStarts("n", "o")
		for _, input := range []string{"n", "o"} {
			start := inputs[input]
			step, _ := taskStepOf(start.prompt)
			r.implement(start.agent, step)
			head, n := r.pullOf(step)
			r.settleCI(n, head, "success")
		}
		tester, step := r.takeStep("f", phase.Testing)
		head, n := r.testerCleanup(step)
		r.assertJoin(step, r.lasts["n"], r.lasts["o"])
		r.settleCI(n, head, "not_completed")
		r.finishStep(tester, "test", testCompletion(head))
		r.awaitTaskState("n", record.TaskDone)
		r.awaitTaskState("o", record.TaskDone)
		r.assertBeforeMerge("before F's required job ends", "f")
		nBefore, oBefore := r.dependentStepSnapshot("n"), r.dependentStepSnapshot("o")
		defects := r.defectCount()
		r.assertAttestation("n", "f", "pass")
		r.assertAttestation("o", "f", "pass")

		r.settleCI(n, head, "failure")
		r.assertFWaiting(n, head, defects)
		r.awaitTesterWake(tester, endCICheck, head)
		// A finished attester must take its new entry before it can report.
		woken, _ := r.takeStep("f", phase.Testing)
		if woken.token != tester.token || woken.session != tester.session {
			t.Fatalf("the failed job woke another tester: %s/%s", woken.token, woken.session)
		}
		r.awaitOwnerNotice("ci-failed", endCICheck)
		r.assertUnchanged("n", nBefore)
		r.assertUnchanged("o", oBefore)
		r.failAttestation(woken, head, "n", "N's worker failed to serialize an empty value")
		fixer, fix := r.takeStep("n", phase.Implementing)
		r.assertReturned(fixer, fix, inputs["n"].agent, "N's worker failed to serialize an empty value")
		r.assertAttestation("n", "f", "fail")
		r.assertAttestation("o", "f", "pass")
		r.assertUnchanged("o", oBefore)
		if got := r.taskStates()["o"]; got != record.TaskDone {
			t.Fatalf("O changed from done to %s when F named only N", got)
		}
		r.assertFWaiting(n, head, defects)
		previous := r.lasts["n"]
		r.implement(fixer, fix)
		fixed, fixedPR := r.pullOf(fix)
		r.syncAgentPush(fix, fixedPR, previous, fixed)
		r.settleCI(fixedPR, fixed, "success")
		again, corrected := r.takeStep("f", phase.Testing)
		if again.session != tester.session || again.token != tester.token {
			t.Fatalf("F's corrected test went to %s/%s, want %s/%s", again.token, again.session, tester.token, tester.session)
		}
		correctedHead, correctedPR := r.pullOf(corrected)
		r.assertJoin(corrected, fixed, r.lasts["o"], head)
		r.syncAgentPush(corrected, correctedPR, head, correctedHead)
		r.settleCI(correctedPR, correctedHead, "success")
		r.assertDispatchCI(correctedHead, "pass")
		r.finishStep(again, "test", testCompletion(correctedHead))
		retro, retrospection := r.takeStep("f", phase.Retro)
		r.retroOf(retro, retrospection)
		merger, merge := r.takeStep("f", phase.Merging)
		merged := r.agentMerges(merger, merge, phase.Verifying)
		r.awaitCloseWaitCheck("k-after")
		if !r.ancestor(fixed, merged) || !r.ancestor(r.lasts["o"], merged) {
			t.Fatalf("F's merge %s does not contain fixed N %s and O %s", merged, fixed, r.lasts["o"])
		}
		r.assertUnchanged("o", oBefore)
		r.assertPass("n", 1)
		r.assertDefects(defects)
		if got := r.d.state().Issues[r.key].Generation; got != 1 {
			t.Fatalf("the issue started generation %d; want generation 1 in verifying", got)
		}
		r.assertStepCommits("n", 1, previous, fixed)
		r.assertStepCommits("f", 1, correctedHead, correctedHead)
		r.assertNoFix("f")
	})
}

func (r *ciFixEndRig) awaitCloseWaitCheck(check string) {
	r.t.Helper()
	testwait.WithinPolling(r.t, stepRecordsWait, 100*time.Millisecond, "verifying to show its wait for "+check, func() bool {
		issue := r.d.state().Issues[r.key]
		return issue.Phase == phase.Verifying && issue.CloseWait != nil &&
			slices.ContainsFunc(issue.CloseWait.Checks, func(wait api.CloseWaitCheckView) bool { return wait.ID == check })
	})
}

func TestARepairedPassedInputRejoinsTheAttestingTask(t *testing.T) {
	r := newCIFixEndRigWith(t, endCIOnly)
	r.giveExplicitCIFixPlan(fmt.Sprintf(`:::plan_task{#p steps="implementer" merges="false"}
Write p.txt, the work of task p.
:::

:::plan_task{#c steps="tester" merges="true" needs="dispatch://%[1]s/artifact/plan-md#b-p" attests="dispatch://%[1]s/artifact/plan-md#b-p"}
Test the work of P.
:::
`, r.key), false, "c", "p")
	r.openGate(phase.Implementing)
	original, work := r.takeStep("p", phase.Implementing)
	r.implement(original, work)
	input, pr := r.pullOf(work)
	r.settleCI(pr, input, "success")
	r.awaitTaskState("p", record.TaskPassed)
	firstTester, first := r.takeStep("c", phase.Testing)
	tested, cpr := r.testerCleanup(first)
	r.settleCI(cpr, tested, "not_completed")

	r.settleCI(pr, input, "failure")
	fixer, repair := r.takeStep("p", phase.Implementing)
	if fixer.token != original.token || repair.branch != work.branch {
		t.Fatalf("P's repair went to %s on %s instead of %s on %s", fixer.token, repair.branch, original.token, work.branch)
	}
	r.inPod(repair.dir, "commit", "--quiet", "--allow-empty", "-m", "Repair the CI failure in P")
	r.inPod(repair.dir, "push", "--quiet", "origin", "HEAD:refs/heads/"+repair.branch)
	fixed := r.repo.Head(t, repair.branch)
	r.syncAgentPush(repair, pr, input, fixed)
	r.finishStep(fixer, "implement", api.HandoffCompleteRequest{Summary: "Repaired P's CI failure.", Commit: fixed})
	var passed string
	if err := r.st.Pool().QueryRow(t.Context(), `select passed_head from plan_tasks where issue = $1 and generation = 1 and task = 'p'`, r.key).Scan(&passed); err != nil {
		t.Fatal(err)
	}
	if passed != fixed {
		t.Fatalf("P's passed head after its repair = %s, want repaired head %s (old head %s)", passed, fixed, input)
	}
	r.settleCI(pr, fixed, "success")
	// The replacement waits for the fake worker to leave its superseded turn.
	firstTester.endTurn()
	_, rejoined := r.takeStep("c", phase.Testing)
	r.assertJoin(rejoined, tested, fixed)
	r.assertFixStarts("p", input, 1)
}

func startCIFixEndC(t *testing.T) (*ciFixEndRig, *stepClaimant, *stepClaimant, taskStep, string, string, int) {
	t.Helper()
	r := newCIFixEndRigWith(t, endCIOnly)
	r.giveExplicitCIFixPlan(fmt.Sprintf(`:::plan_task{#p steps="implementer" merges="false"}
Write p.txt, the work of task p.
:::

:::plan_task{#c steps="tester" merges="true" needs="dispatch://%[1]s/artifact/plan-md#b-p" attests="dispatch://%[1]s/artifact/plan-md#b-p"}
Test the work of P.
:::
`, r.key), false, "c", "p")
	r.openGate(phase.Implementing)
	p := r.passInput("p")
	tester, step := r.takeStep("c", phase.Testing)
	former, n := r.pullOf(step)
	// C's former head must not be P's current head. A CI failure at that
	// shared commit would legitimately be a failure of P's own CI too.
	if former == r.lasts["p"] {
		former, n = r.testerCleanup(step)
	}
	r.settleCI(n, former, "not_completed")
	head, n := r.testerCleanup(step)
	r.assertJoin(step, r.lasts["p"], former)
	return r, p, tester, step, former, head, n
}

func (r *ciFixEndRig) passInput(task string) *stepClaimant {
	r.t.Helper()
	agent, step := r.takeStep(task, phase.Implementing)
	r.implement(agent, step)
	head, n := r.pullOf(step)
	r.settleCI(n, head, "success")
	return agent
}

// The fake tester pushes the clean-up commit. The real repository, pull request
// read, and synchronize fact must all agree on the new head before CI can fail.
func (r *ciFixEndRig) testerCleanup(step taskStep) (string, int) {
	r.t.Helper()
	old, n := r.pullOf(step)
	r.inPod(step.dir, "fetch", "--quiet", "origin")
	r.inPod(step.dir, "merge", "--quiet", "--ff-only", "origin/"+step.branch)
	r.inPod(step.dir, "commit", "--quiet", "--allow-empty", "-m", "Record the tester's reproducibility note")
	r.inPod(step.dir, "push", "--quiet", "origin", "HEAD:refs/heads/"+step.branch)
	head := r.inPod(step.dir, "rev-parse", "HEAD")
	if head == old || r.repo.Head(r.t, step.branch) != head {
		r.t.Fatalf("tester's cleanup did not move %s from %s to %s", step.branch, old, head)
	}
	r.pullEvent(step, n, head, "synchronize", map[string]string{"before": old, "sender": "tester"})
	r.awaitPullHead(n, head)
	return head, n
}

func (r *ciFixEndRig) awaitPullHead(number int, head string) {
	r.t.Helper()
	testwait.WithinPolling(r.t, stepRecordsWait, 50*time.Millisecond, fmt.Sprintf("pull request #%d recorded at %s", number, head), func() bool {
		var held bool
		if err := r.st.Pool().QueryRow(r.t.Context(), `select exists (select 1 from pull_requests
			where issue = $1 and repo = $2 and number = $3 and head_sha = $4)`, r.key, liveRepo, number, head).Scan(&held); err != nil {
			r.t.Fatal(err)
		}
		return held
	})
}

func (r *ciFixEndRig) syncAgentPush(step taskStep, number int, before, head string) {
	r.t.Helper()
	if head == before {
		r.t.Fatalf("the agent did not advance %s from %s", step.branch, before)
	}
	r.pullEvent(step, number, head, "synchronize", map[string]string{"before": before})
	r.awaitPullHead(number, head)
}

func startCIFixEndE(t *testing.T) (*ciFixEndRig, *stepClaimant) {
	t.Helper()
	r := newCIFixEndRigWith(t, endCIOnly)
	r.giveExplicitCIFixPlan(fmt.Sprintf(`:::plan_task{#q steps="implementer" merges="false"}
Write q.txt, the work of task q.
:::

:::plan_task{#e steps="tester" merges="true" needs="dispatch://%[1]s/artifact/plan-md#b-q" attests="dispatch://%[1]s/artifact/plan-md#b-q"}
Test and merge the work of Q.
:::
`, r.key), false, "e", "q")
	r.openGate(phase.Implementing)
	return r, r.passInput("q")
}

// Register the plan through Dispatch and the daemon. Refusal of an older
// component is not evidence for this case; never retry with implicit attests.
func (r *ciFixEndRig) giveExplicitCIFixPlan(plan string, several bool, attester string, inputs ...string) {
	r.t.Helper()
	status, body := r.dispatchRequest(http.MethodPost, "/api/v1/issues/"+r.key+"/artifacts",
		map[string]string{"name": "plan.md", "content": plan}, "X-Dispatch-User", "step-records")
	if status != http.StatusCreated {
		if (status == http.StatusBadRequest || status == http.StatusUnprocessableEntity) && strings.Contains(string(body), "does not declare attribute") &&
			strings.Contains(string(body), "attests") {
			r.t.Skipf("requires Dispatch support for the plan_task attests attribute: %s", body)
		}
		r.t.Fatalf("upload the explicit CI fix plan = %d %s; want 201", status, body)
	}
	var uploaded struct {
		Artifact struct{ ID string } `json:"artifact"`
	}
	if err := json.Unmarshal(body, &uploaded); err != nil || uploaded.Artifact.ID == "" {
		r.t.Fatalf("read the explicit CI fix plan ID: %s, %v", body, err)
	}
	if status, body := r.registerPlan(uploaded.Artifact.ID, 1); status != http.StatusOK {
		if several && status == http.StatusConflict && strings.Contains(body, "2 tasks that merge") {
			r.t.Skipf("requires several independently merging tasks: %s", body)
		}
		r.t.Fatalf("register the explicit CI fix plan = %d %s; want 200", status, body)
	}
	var stored bool
	var value []byte
	if err := r.st.Pool().QueryRow(r.t.Context(), `select to_jsonb(t) ? 'attests', to_jsonb(t)->'attests'
		from plan_tasks t where issue = $1 and generation = 1 and task = $2`, r.key, attester).Scan(&stored, &value); err != nil {
		r.t.Fatalf("read the stored attestation targets of %s: %v", attester, err)
	}
	if !stored {
		r.t.Skip("requires daemon support for explicit attestation targets")
	}
	var got []string
	if err := json.Unmarshal(value, &got); err != nil || !slices.Equal(got, inputs) {
		r.t.Fatalf("the selected plan stores %s attesting %q, want %q (error: %v)", attester, got, inputs, err)
	}
}

func (r *ciFixEndRig) walkCIFixEndE(q *stepClaimant, hasM, returnE bool) {
	r.t.Helper()
	var mBefore dependentStepSnapshot
	if hasM {
		mBefore = r.dependentStepSnapshot("m")
	}
	tester, step := r.takeStep("e", phase.Testing)
	head, n := r.testerCleanup(step)
	r.settleCI(n, head, "success")
	r.finishStep(tester, "test", testCompletion(head))
	retro, retrospection := r.takeStep("e", phase.Retro)
	r.retroOf(retro, retrospection)
	merger, _ := r.takeStep("e", phase.Merging)
	before := r.dependentStepSnapshot("q")
	testerBefore := r.dependentStepSnapshot("e")
	defects := r.defectCount()
	r.settleCI(n, head, "failure")
	r.assertTesterWakes(tester, 0, endCICheck)
	r.assertUnchanged("q", before)
	r.assertUnchanged("e", testerBefore)
	r.assertDefects(defects)
	r.assertNoFix("e")
	if state := r.d.state().Issues[r.key].Phase; state != phase.Merging {
		r.t.Fatalf("E left merging on a CI failure before the merger reported: %s", state)
	}
	if !returnE {
		return
	}

	const reason = "CI_FAILURE: the queued change fails the required unit job"
	if status, body := r.d.request(http.MethodPost, "/legion/v1/phase/backward", api.PhaseBackwardRequest{
		GrantID: merger.grant(), To: phase.Implementing, Task: "e", Reason: reason,
	}, false); status != http.StatusOK {
		r.t.Fatalf("merger's request to return E: %d %s; want 200", status, body)
	}
	merger.endTurn()
	r.awaitTesterWake(tester, reason)
	woken, _ := r.takeStep("e", phase.Testing)
	if woken.token != tester.token || woken.session != tester.session {
		r.t.Fatalf("the failed merge woke another tester: %s/%s", woken.token, woken.session)
	}
	r.awaitOwnerNotice("ci-failed", endCICheck)
	r.assertUnchanged("q", before)
	r.failAttestation(woken, head, "q", "Q's serializer produced an invalid record")
	if hasM {
		r.assertUnchanged("m", mBefore)
		if state := r.taskStates()["m"]; state != record.TaskDone {
			r.t.Fatalf("returning Q moved M from done to %s", state)
		}
	}
	fixed := r.returnAndPass("q", q, "Q's serializer produced an invalid record")
	again, corrected := r.takeStep("e", phase.Testing)
	r.assertJoin(corrected, fixed, head)
	r.assertDefects(defects)
	if hasM {
		r.assertUnchanged("m", mBefore)
		if r.taskStates()["m"] != record.TaskDone {
			r.t.Fatalf("returning Q disturbed M: %v", r.taskStates())
		}
	}
	correctedHead, correctedNumber := r.pullOf(corrected)
	r.syncAgentPush(corrected, correctedNumber, head, correctedHead)
	r.settleCI(correctedNumber, correctedHead, "success")
	r.finishStep(again, "test", testCompletion(correctedHead))
	m, s := r.takeStep("e", phase.Merging)
	merged := r.agentMerges(m, s, phase.Done)
	if !r.ancestor(fixed, merged) {
		r.t.Fatalf("E merged at %s without Q's repair %s", merged, fixed)
	}
	if hasM {
		r.assertUnchanged("m", mBefore)
		if !r.ancestor(r.lasts["m"], merged) {
			r.t.Fatalf("E's final merge %s lacks M's already-merged work %s", merged, r.lasts["m"])
		}
	}
	r.awaitProjectFixCount(0)
}

func (r *ciFixEndRig) awaitTaskState(task string, want record.TaskState) {
	r.t.Helper()
	testwait.WithinPolling(r.t, stepRecordsWait, 50*time.Millisecond, fmt.Sprintf("task %s in state %s", task, want), func() bool {
		return r.taskStates()[task] == want
	})
}

func (r *ciFixEndRig) assertUnchanged(task string, before dependentStepSnapshot) {
	r.t.Helper()
	if got := r.dependentStepSnapshot(task); got != before {
		r.t.Fatalf("%s changed before it was named in a returned attestation: before %+v, after %+v", task, before, got)
	}
}

func (r *ciFixEndRig) failAttestation(tester *stepClaimant, head, failed, reason string) {
	r.t.Helper()
	if state := r.d.claim(tester.token).State; state != string(supervise.StateWorking) {
		tester.send(shimwire.AgentStart{})
		tester.waitState(supervise.StateWorking)
	}
	r.finishStep(tester, "test", api.HandoffCompleteRequest{
		Summary: reason, Commit: head, Verdict: "fail", FailedTasks: []string{failed},
		Report: string(r.encode(map[string]any{"schemaVersion": 1, "phase": "test", "issue": r.key, "summary": reason})),
	})
}

func (r *ciFixEndRig) returnAndPass(task string, original *stepClaimant, reason string) string {
	r.t.Helper()
	c, step := r.takeStep(task, phase.Implementing)
	r.assertReturned(c, step, original, reason)
	previous := r.lasts[task]
	r.implement(c, step)
	head, n := r.pullOf(step)
	r.syncAgentPush(step, n, previous, head)
	r.settleCI(n, head, "success")
	return head
}

func (r *ciFixEndRig) assertReturned(c *stepClaimant, step taskStep, original *stepClaimant, reason string) {
	r.t.Helper()
	if c.token != original.token || c.session != original.session || step.place != 1 || !strings.Contains(step.text, reason) {
		r.t.Fatalf("%s returned to %s/%s step %d, with prompt %q; want original implementer %s/%s, step 1, and reason %q",
			step.task, c.token, c.session, step.place, step.text, original.token, original.session, reason)
	}
	r.assertPass(step.task, 1)
}

func (r *ciFixEndRig) assertJoin(step taskStep, ancestors ...string) {
	r.t.Helper()
	head := r.repo.Head(r.t, step.branch)
	for _, expected := range ancestors {
		if expected == "" || !r.ancestor(expected, head) {
			r.t.Fatalf("%s's head %s lacks expected input %q", step.task, head, expected)
		}
	}
}

func (r *ciFixEndRig) assertAttestation(input, attester, want string) {
	r.t.Helper()
	var got string
	if err := r.st.Pool().QueryRow(r.t.Context(), `select verdict from task_attestations
		where issue = $1 and generation = 1 and task = $2 and attester = $3 and position = 1`,
		r.key, input, attester).Scan(&got); err != nil {
		r.t.Fatalf("read %s's attestation on %s: %v", attester, input, err)
	}
	if got != want {
		r.t.Fatalf("%s's attestation on %s = %q; want %q", attester, input, got, want)
	}
}

func (r *ciFixEndRig) assertNoFix(task string) {
	r.t.Helper()
	r.drainMessages()
	r.assertFixStarts(task, "", 0)
	found := false
	for _, s := range r.readStepHistory() {
		if s.Task != task || s.Kind != "step" {
			continue
		}
		found = true
		if s.FixCheck != "" {
			r.t.Fatalf("a CI failure for %s started a fix: %+v", task, s)
		}
	}
	if !found {
		r.t.Fatalf("Dispatch did not enumerate any step of %s; cannot check that none were a fix", task)
	}
}

func (r *ciFixEndRig) defectCount() int {
	r.t.Helper()
	var n int
	if err := r.st.Pool().QueryRow(r.t.Context(), `select count(*) from defects where issue = $1`, r.key).Scan(&n); err != nil {
		r.t.Fatal(err)
	}
	return n
}

func (r *ciFixEndRig) assertDefects(before int) {
	r.t.Helper()
	if got := r.defectCount(); got != before {
		r.t.Fatalf("daemon made an unreported defect: %d before, %d now", before, got)
	}
}

func (r *ciFixEndRig) roleMessages(c *stepClaimant, names ...string) []listenerPublish {
	r.t.Helper()
	var messages []listenerPublish
	for _, m := range r.notices.acceptedOn(notify.RoleTopicPrefix + string(c.token)) {
		text := m.Message + " " + m.Payload
		for _, name := range names {
			if !strings.Contains(text, name) {
				text = ""
				break
			}
		}
		if text != "" {
			messages = append(messages, m)
		}
	}
	return messages
}

func (r *ciFixEndRig) awaitRoleMessage(c *stepClaimant, names ...string) {
	r.t.Helper()
	testwait.WithinPolling(r.t, stepRecordsWait, 50*time.Millisecond, fmt.Sprintf("message to %s naming %q", c.token, names), func() bool {
		return len(r.roleMessages(c, names...)) > 0
	})
}

func (r *ciFixEndRig) awaitTesterWake(c *stepClaimant, names ...string) {
	r.t.Helper()
	r.awaitRoleMessage(c, names...)
	r.assertTesterWakes(c, 1, names...)
}

func (r *ciFixEndRig) assertTesterWakes(c *stepClaimant, want int, names ...string) {
	r.t.Helper()
	r.drainMessages()
	if messages := r.roleMessages(c, names...); len(messages) != want {
		r.t.Fatalf("tester %s got %d wakes naming %q, want %d: %+v", c.token, len(messages), names, want, messages)
	}
}

func (r *ciFixEndRig) assertFWaiting(number int, head string, defects int) {
	r.t.Helper()
	r.assertBeforeMerge("F has a failed required check", "f")
	r.assertDefects(defects)
	r.assertNoFix("f")
	if state := r.taskStates()["f"]; state == record.TaskStopped || state == record.TaskLeft {
		r.t.Fatalf("daemon cancelled F while its required CI check failed: %s", state)
	}
	r.githubMu.Lock()
	merge := r.merged[number]
	r.githubMu.Unlock()
	if merge != "" {
		r.t.Fatalf("GitHub merged F at %s while %s failed", merge, endCICheck)
	}
	r.mu.Lock()
	attempts := r.mainMerges
	r.mu.Unlock()
	if attempts != 0 {
		r.t.Fatalf("a merger tried to write main %d times while F's required job failed", attempts)
	}
	r.assertDispatchCI(head, "fail")
}

func (r *ciFixEndRig) assertDispatchCI(head, want string) {
	r.t.Helper()
	var results struct {
		Checks []struct {
			BlockID string `json:"block_id"`
			CI      *struct {
				State string `json:"state"`
				Head  string `json:"commit"`
			} `json:"ci"`
		} `json:"checks"`
	}
	if err := r.personRead("/api/v1/issues/"+r.key+"/results?at="+head, &results); err != nil {
		r.t.Fatalf("read Dispatch results at %s: %v", head, err)
	}
	for _, check := range results.Checks {
		if check.BlockID == endCICheck && check.CI != nil && check.CI.State == want && check.CI.Head == head {
			return
		}
	}
	r.t.Fatalf("Dispatch results do not show %s = %s at %s: %+v", endCICheck, want, head, results.Checks)
}
