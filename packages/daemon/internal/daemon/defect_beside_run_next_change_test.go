package daemon

import (
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

// TestDefectsBesideARunHoldTheDaemonsNextChangeUntilTheWaitingWorkIsDelivered runs the issue
// architect's next-change policy with the fake runtime, a GitHub stand-in and a scratch Dispatch.
// Dispatch reads the repository from the stand-in at the project's setup, and each pull request from
// the webhook of its opening. B, Y and W each have an implementation and a review task that attests
// it, W needs Y, and Z needs W and does not merge. Y's implementer declares a wait of 24 hours before
// A merges. A merges by a GitHub webhook while B's implementer runs and A's retro starts beside the
// merge. While both run, A's merger reports a defect after the merge (R23), a failed check that
// Dispatch finds at A's merge commit fails the tester's waiting report of A, and the architect
// records a failed check of the deployed build, whose health endpoint serves the head of main. The
// first two are task defects, read from the issue's workflow; Dispatch keeps the third as an open
// defect of the issue, read from the issue's close state (GET /api/v2/issues/<key>/close). Each is
// read once: the merger's report and the deployed result right after Dispatch answers their writes,
// and the failed check right after the event of Dispatch's settlement of the tester's report. Each
// hold of the next change is judged after the daemon has applied a read of the issue at or after the
// last Dispatch revision of the issue; the hold while Y waits is judged when no claim of the issue
// takes a turn. The test requires one delivered message to the architect for each defect, counted
// once all deliveries of the issue are settled and the architect's relay inbox has taken a later
// fence; B and A's retro to go on in their one process up to their reports; the fixes to stay
// unstarted while B runs, while Y waits and W needs Y, and while Z remains; and each fix to start
// exactly once, bound to its defect, granted only after the protected deliveries of Y and W and the
// accepted report of Z. Before the
// daemon boots, the rig writes the daemon's own record of the issue's admission, as the owner-steps
// rig does: the check starts with an admitted issue whose architect runs its plan, and that record
// holds no Dispatch or GitHub fact. It runs in
// //packages/daemon/internal/daemon:defect_beside_run_next_change_test, which sets
// LEGION_TEST_DEFECT_BESIDE_RUN.
func TestDefectsBesideARunHoldTheDaemonsNextChangeUntilTheWaitingWorkIsDelivered(t *testing.T) {
	if os.Getenv("LEGION_TEST_DEFECT_BESIDE_RUN") == "" {
		t.Skip("runs in //packages/daemon/internal/daemon:defect_beside_run_next_change_test")
	}
	t.Parallel()
	s := newNextChangeRun(t)
	r, client, issue := s.r, s.client, s.r.key
	s.repositoryRead()
	s.phase("Dispatch read the repository")
	base := r.repo.Head(t, "main")
	a, b, y, w := s.open("a", base), s.open("b", base), s.open("y", base), s.open("w", base)
	current := s.implementation(a, "") + s.checking("a-review", "reviewer", a, "Review a.") +
		s.implementation(b, "") + s.checking("b-review", "reviewer", b, "Review b.") +
		s.implementation(y, "") + s.checking("y-review", "reviewer", y, "Review y.") +
		s.implementation(w, "y") + s.checking("w-review", "reviewer", w, "Review w.") +
		fmt.Sprintf(":::plan_task{#z role=\"implementer\" needs=%q merges=\"false\" workspace=\"worktree\"}\nWrite the notes of y and w.\n:::\n\n", s.ref("w"))
	artifact := r.document("plan.md", current)
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("the architect's registration of the plan = %d %s, want 200", status, body)
	}
	approveTypedPlan(r)
	s.phase("the plan was approved")

	yTask := s.take("y", claim.RoleImplementer, base, 0)
	wait := s.declareExactWait(yTask, time.Now().UTC().Truncate(time.Second).Add(24*time.Hour))
	yTask.worker.endTurn()
	if slot := typedPlanSlot(t, readTypedPlan(t, client, issue), "w"); slot.Ready || slot.LaunchReady || slot.Attempt != "" {
		t.Fatalf("UNKNOWN: W does not wait for Y before A merges: %+v", slot)
	}

	aTask := s.take("a", claim.RoleImplementer, base, 0)
	aTask.submit(t, client, a.published("a is ready"))
	aTask.worker.endTurn()
	s.aRun = aTask.start.Run
	s.passed(a, "a-review")
	bTask := s.take("b", claim.RoleImplementer, base, 0)
	bRun := s.running("B", "b", bTask)
	aMerger := s.generatedBy("merger", aTask, a)
	retro := s.running("A's retro", "generated/retro/1/"+aTask.saved.Task, s.generatedBy("retro", aTask, a))
	aMerge, _ := landPull(r, s.listener, a.branch, a.head, a.pull)
	s.phase("A merged")
	if !attestationAttempt(t, readTypedPlan(t, client, issue), s.aRun).Delivered {
		t.Fatalf("UNKNOWN: Dispatch finalized A's protected merge %s but does not deliver A", aMerge)
	}
	merged := readTypedPlan(t, client, issue)
	s.goesOn(merged, "when A merged", bRun, "")
	s.goesOn(merged, "when A merged", retro, "")

	mergerDefect, err := aMerger.send(t, client, report.Facts{Summary: "Incidental defect in a's merged work: an empty input loses its error.",
		Verdict: "fail", Commit: a.head, FailedTasks: []string{"a"}})
	if err != nil {
		t.Fatalf("Dispatch refused the defect report that A's merger sent after the merge under R23: %v", err)
	}
	afterReport := readTypedPlan(t, client, issue)
	s.mergerEvidence(aMerger, mergerDefect.ID, a)
	s.besideDefect("the merger's defect report after the merge", mergerDefect.ID, &afterReport, bRun, retro)
	aMerger.worker.endTurn()
	s.phase("the merger's defect was read and noticed")

	verification := r.document("verification.md", `:::check{#proof when="before_merge" surface="cli" run="check the change" negative_control="Break the change and require a failure."}
Each change passes its proof on its reported revision.
:::

:::check{#deployed-health when="after_merge" surface="api" run="GET /healthz on the deployed build" negative_control="Deploy a build whose health endpoint fails and require a failure."}
GET /healthz on the deployed build returns HTTP 200.
:::
`)
	r.person(http.MethodPost, "/api/v1/artifacts/"+verification+"/reviews", map[string]string{"state": "approved"}, http.StatusCreated, nil)
	for _, work := range []besideWork{b, y, w} {
		r.person(http.MethodPost, "/api/v1/issues/"+issue+"/results", map[string]string{
			"check": "proof", "verdict": "pass", "commit": work.head, "surface": "cli", "run": "check " + work.id,
			"observed": "The proof of " + work.id + " passed.", "negative_control": "Break the change and require a failure.",
		}, http.StatusCreated, nil)
	}
	current += s.afterMerge("a-test", "tester", a, "Test a's merged work.")
	updateTypedPlan(r, artifact, 2, current, http.StatusOK)
	tester := s.take("a-test", claim.RoleTester, a.head, a.pull, 0)
	testReport := tester.submit(t, client, report.Facts{Summary: "Tested a.", Verdict: "pass", Commit: a.head, Body: "{}"})
	if decision := attestationAttempt(t, readTypedPlan(t, client, issue), tester.start.Run).Decision; decision != "waiting" {
		t.Fatalf("UNKNOWN: the tester's report of a was decided %q before its check ran, want waiting", decision)
	}
	before := s.maxSeq()
	failed := s.failedCheck(aMerge)
	s.settlement(before, "a-test")
	settled := readTypedPlan(t, client, issue)
	s.testedFailure(tester, failed)
	s.besideDefect("the failed check after the merge", testReport.ID, &settled, bRun, retro)
	tester.worker.endTurn()
	s.phase("the failed check's defect was read and noticed")

	deployed := s.deployedCheck(a, aMerge)
	s.besideDefect("the architect's failed check of the deployed build", deployed, nil, bRun, retro)
	s.phase("the deployed check's defect was read and noticed")

	for i, receipt := range s.receipts {
		id := fmt.Sprintf("fix-%d", i+1)
		s.fixes = append(s.fixes, id)
		current += fmt.Sprintf(":::plan_task{#%s role=\"implementer\" merges=\"true\" workspace=\"worktree\" fixes_defect=%q}\nFix the defect that %s found in a's merged work.\n:::\n\n", id, receipt, receipt)
	}
	updateTypedPlan(r, artifact, 3, current, http.StatusOK)
	readTypedPlan(t, client, issue)
	s.holdsWhile("after the next change was recorded while B runs", retro, bRun)
	s.phase("the hold while B runs was judged")

	s.goesOn(readTypedPlan(t, client, issue), "before B reported", bRun, "")
	bReport := bTask.submit(t, client, b.published("b is ready"))
	bTask.worker.endTurn()
	s.passed(b, "b-review")
	bMerger := s.generatedBy("merger", bTask, b)
	bMerge, _ := landPull(r, s.listener, b.branch, b.head, b.pull)
	bMerger.submit(t, client, s.mergeFacts(b, bMerge))
	bMerger.worker.endTurn()
	s.goesOn(readTypedPlan(t, client, issue), "before A's retro reported", retro, "")
	retroReport := retro.task.submit(t, client, report.Facts{Summary: "Retro of A.", Rating: new(4), RatingReason: new("The plan gave a an independent review.")})
	retro.task.worker.endTurn()
	finished := readTypedPlan(t, client, issue)
	s.goesOn(finished, "after B merged", bRun, bReport.ID)
	s.goesOn(finished, "after A's retro reported", retro, retroReport.ID)
	if !attestationAttempt(t, finished, bRun.task.start.Run).Delivered {
		t.Fatalf("UNKNOWN: B is not delivered after its merge: %+v", attestationAttempt(t, finished, bRun.task.start.Run))
	}
	s.retroDone(bTask, b)
	s.phase("B was delivered and the retros reported")

	s.idleWhileWaits("while Y waits and W needs Y", wait, yTask)
	s.phase("the hold while Y waits was judged")

	s.endWait(wait, yTask)
	yTask.submit(t, client, y.published("y is ready"))
	yTask.worker.endTurn()
	s.passed(y, "y-review")
	yMerger := s.generatedBy("merger", yTask, y)
	yMerge, yDelivered := landPull(r, s.listener, y.branch, y.head, y.pull)
	yMerger.submit(t, client, s.mergeFacts(y, yMerge))
	yMerger.worker.endTurn()
	s.retroDone(yTask, y)
	s.phase("Y was delivered")
	wTask := s.take("w", claim.RoleImplementer, "", 0)
	if granted := s.teamSeq(wTask.start.Run); granted < yDelivered {
		t.Fatalf("Dispatch granted W at sequence %d, not after Y's protected delivery at sequence %d", granted, yDelivered)
	}
	wTask.submit(t, client, w.published("w is ready"))
	wTask.worker.endTurn()
	s.passed(w, "w-review")
	wMerger := s.generatedBy("merger", wTask, w)
	wMerge, wDelivered := landPull(r, s.listener, w.branch, w.head, w.pull)
	wMerger.submit(t, client, s.mergeFacts(w, wMerge))
	wMerger.worker.endTurn()
	s.retroDone(wTask, w)
	s.phase("W was delivered")
	zTask := s.take("z", claim.RoleImplementer, "", 0)
	zHead := r.repo.Commit(t, claim.IssueBranch(issue)+".z", map[string]string{"z.txt": "z\n"}, "Write the notes of y and w")
	s.holdsWhile("after Y and W were delivered while Z runs")
	s.phase("the hold while Z runs was judged")

	mark, reported := len(r.rt.Calls()), s.maxSeq()
	zReport := zTask.submit(t, client, report.Facts{Summary: "Wrote the notes of y and w.", Commit: zHead, Body: "{}"})
	zTask.worker.endTurn()
	done := s.reportedAt(reported, zTask, zReport.ID)
	boundaries := []nextChangeBoundary{{"Y's protected delivery", yDelivered}, {"W's protected delivery", wDelivered}, {"the acceptance of Z's report", done}}
	for i, id := range s.fixes {
		fix := takeAttestationTask(r, client, id, claim.RoleImplementer, "", 0)
		s.startedOnce(fix, id, s.receipts[i], mark, boundaries, zTask, zReport.ID, yTask, wTask)
	}
	s.phase("the fixes started")
	final := readTypedPlan(t, client, issue)
	want := []dispatch.WorkflowDefect{{Attempt: s.aRun, Receipt: s.receipts[0]}, {Attempt: s.aRun, Receipt: s.receipts[1]}}
	byReceipt := func(x, y dispatch.WorkflowDefect) int { return strings.Compare(x.Receipt, y.Receipt) }
	if got := slices.SortedFunc(slices.Values(final.Defects), byReceipt); !slices.Equal(got, slices.SortedFunc(slices.Values(want), byReceipt)) {
		t.Fatalf("after Y and W were delivered the issue holds task defects %+v, want %+v", got, want)
	}
	if open, all := slices.Sorted(slices.Values(s.openDefects())), slices.Sorted(slices.Values(s.receipts)); !slices.Equal(open, all) {
		t.Fatalf("after Y and W were delivered the issue holds open defects %q, want %q", open, all)
	}
	for i, id := range s.fixes {
		if final.Plan == nil || !slices.ContainsFunc(final.Plan.Tasks, func(task dispatch.WorkflowTask) bool { return task.ID == id && task.FixesDefect == s.receipts[i] }) {
			t.Fatalf("the next change lacks task %s for defect %s: %+v", id, s.receipts[i], final.Plan)
		}
		s.noticedOnce(s.receipts[i])
	}
	s.goesOn(final, "after the next change started", bRun, bReport.ID)
	s.goesOn(final, "after the next change started", retro, retroReport.ID)
	s.phase("the notices were counted")
}
