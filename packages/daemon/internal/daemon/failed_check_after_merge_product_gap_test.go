//go:build product_gap

package daemon

import (
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestDispatchFindsAFailedCheckAfterTheMergeOfADeliveredTask is the second defect source of the
// check v-defect-beside-run, "Dispatch finds a failed check after the merge", with the fake runtime,
// a GitHub stand-in and a scratch Dispatch. It reads those words as a failed result of A's approved
// before_merge check, recorded after A merged at A's reported head and at its merge commit, while a
// tester's pass of A at A's head waits for that check. The test requires Dispatch to record the
// tester's report as a defect of A's delivered attempt.
func TestDispatchFindsAFailedCheckAfterTheMergeOfADeliveredTask(t *testing.T) {
	t.Parallel()
	s := newBesideRun(t)
	r, client, issue := s.r, s.client, s.r.key
	base := r.repo.Head(t, "main")
	a := s.work("a", base)
	current := s.implementation(a, "") + s.checking("a-review", "reviewer", a, "Review a.")
	artifact := r.document("plan.md", current)
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("the architect's registration of the plan = %d %s, want 200", status, body)
	}
	approveTypedPlan(r)

	aTask := takeAttestationTask(r, client, "a", claim.RoleImplementer, base, 0)
	aTask.submit(t, client, a.published("a is ready"))
	aTask.worker.endTurn()
	s.aRun = aTask.start.Run
	s.pass(a, "a-review")
	aMerger := s.generated("merger", aTask, a)
	aMerge, _ := landPull(r, s.listener, a.branch, a.head, a.pull)
	aMerger.submit(t, client, s.mergeFacts(a, aMerge))
	aMerger.worker.endTurn()
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "Dispatch to deliver A at its protected merge", func() bool {
		return attestationAttempt(t, readTypedPlan(t, client, issue), s.aRun).Delivered
	})

	verification := r.document("verification.md", `:::check{#a-proof when="before_merge" surface="cli" run="check a" negative_control="Break a and require a failure."}
a passes on its reported revision.
:::
`)
	r.person(http.MethodPost, "/api/v1/artifacts/"+verification+"/reviews", map[string]string{"state": "approved"}, http.StatusCreated, nil)
	updateTypedPlan(r, artifact, 2, current+s.afterMerge("a-test", "tester", a, "Test a's merged work."), http.StatusOK)
	tester := takeAttestationTask(r, client, "a-test", claim.RoleTester, a.head, a.pull, 0)
	testReport := tester.submit(t, client, report.Facts{Summary: "Tested a.", Verdict: "pass", Commit: a.head, Body: "{}"})
	if decision := attestationAttempt(t, readTypedPlan(t, client, issue), tester.start.Run).Decision; decision != "waiting" {
		t.Fatalf("UNKNOWN: the tester's report of a was decided %q before its check ran, want waiting", decision)
	}
	for _, commit := range []string{a.head, aMerge} {
		r.person(http.MethodPost, "/api/v1/issues/"+issue+"/results", map[string]string{
			"check": "a-proof", "verdict": "fail", "commit": commit, "surface": "cli", "run": "check a",
			"observed": "The check of a failed after its merge.", "negative_control": "Break a and require a failure.",
		}, http.StatusCreated, nil)
	}

	want := dispatch.WorkflowDefect{Attempt: s.aRun, Receipt: testReport.ID}
	var view dispatch.WorkflowSnapshot
	if !testwait.Holds(stepRecordsWait, testwait.Poll, func() bool {
		view = readTypedPlan(t, client, issue)
		return slices.Contains(view.Defects, want)
	}) {
		t.Fatalf("Dispatch found no failed check after the merge of a: defects %+v, want %+v; the tester's report is decided %q; the issue's checks are %+v",
			view.Defects, want, attestationAttempt(t, view, tester.start.Run).Decision, view.Checks)
	}
	tester.worker.endTurn()
}
