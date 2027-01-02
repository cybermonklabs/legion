package daemon

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestTheDefaultRoundReturnsTheWorkOnceAndAcceptanceWaitsForBothNewPasses runs the default task
// graph on real Dispatch with no custom plan. The test and the review of one reported
// implementation run together on two agents at its exact revision: the review is delivered while
// the test's turn runs. Both fail there. The implementation does not return at the first failure:
// it returns once, after both findings, with both of them. On the new work the test passes while the
// review is held, and acceptance does not start; once the review passes, the architect's acceptance
// starts, and its brief names each current pass report by its receipt and attempt and names neither
// earlier failure.
func TestTheDefaultRoundReturnsTheWorkOnceAndAcceptanceWaitsForBothNewPasses(t *testing.T) {
	t.Parallel()
	r, client := newConfiguredAttestationRig(t, func(r *tasksRig) {
		if view := readTypedPlan(t, typedPlanDispatchClient(t, r.cfg), r.key); view.Plan != nil {
			t.Fatalf("the issue already has a selected plan: %+v", view.Plan)
		}
		r.holdArchitectPrompt = func(p shimwire.Prompt) bool {
			line, _, _ := strings.Cut(p.Message, "\n")
			return strings.HasPrefix(line, "Work on task ") && strings.HasSuffix(line, " of "+r.key+" as acceptance.")
		}
	})
	base := r.repo.Head(t, "main")
	approveTypedPlan(r)
	view := func() dispatch.WorkflowSnapshot { return readTypedPlan(t, client, r.key) }
	implementerAttempts := func(stage string, want int) []dispatch.WorkflowAttempt {
		t.Helper()
		attempts := taskAttempts(view(), "implementer")
		if len(attempts) != want {
			t.Fatalf("%s: the implementation has %d attempts %+v, want %d: the default round returns the implementation once after both findings",
				stage, len(attempts), attempts, want)
		}
		return attempts
	}
	acceptanceHeld := func(stage string) {
		t.Helper()
		snapshot := view()
		if slot := typedPlanSlot(t, snapshot, "acceptance"); slot.Ready || slot.LaunchReady || slot.Attempt != "" ||
			len(taskAttempts(snapshot, "acceptance")) != 0 {
			t.Fatalf("%s: acceptance started (slot %+v): acceptance starts only when both current passes count", stage, slot)
		}
	}

	planned := takeAttestationTask(r, client, "planner", claim.RolePlanner, "", 0)
	selected := view()
	if selected.Plan == nil || selected.Plan.Source != "default" {
		t.Fatalf("the planner did not start on the default task graph: %+v", selected.Plan)
	}
	planned.submit(t, client, report.Facts{Summary: "Planned the change.", Body: "{}"})
	planned.worker.endTurn()

	work := takeAttestationTask(r, client, "implementer", claim.RoleImplementer, "", 0)
	first := r.repo.Commit(t, "default-work", map[string]string{"work.txt": "first change\n"}, "Implement the change")
	provider, pull := attestationPull(r, "default-work", first, base)
	approveAttestationCheck(r)
	implemented := work.submit(t, client, report.Facts{Summary: "Implemented the change.", Commit: first, Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: liveRepo, Number: pull}})
	work.worker.endTurn()

	tester := takeAttestationTask(r, client, "tester", claim.RoleTester, first, 0)
	if !testwait.Holds(20*time.Second, testwait.Poll, func() bool {
		r.attach(claim.RoleReviewer)
		for _, c := range r.claims {
			if c != tester.worker && c.issue == r.key && c.role == claim.RoleReviewer && len(c.prompts) > 0 {
				return true
			}
		}
		return false
	}) {
		t.Fatalf("the review got no delivery while the test's turn ran on its own agent: reviewer attempts %+v", taskAttempts(view(), "reviewer"))
	}
	reviewer := takeAttestationTask(r, client, "reviewer", claim.RoleReviewer, first, pull)
	together := view()
	for _, check := range []attestationTask{tester, reviewer} {
		if attempt := attestationAttempt(t, together, check.start.Run); attempt.Report != nil {
			t.Fatalf("the %s reported before both default checks were delivered: %+v", attempt.Definition.ID, attempt)
		}
		requireAttestationInputs(t, together, check.start.Run, []dispatch.WorkflowInput{{Attempt: implemented.Run, Attests: true}})
	}
	if tester.worker.token == reviewer.worker.token || tester.placement.Revision != first || reviewer.placement.Revision != first {
		t.Fatalf("the default test %s at %s and review %s at %s do not run together on two agents at the reported revision %s",
			tester.worker.token, tester.placement.Revision, reviewer.worker.token, reviewer.placement.Revision, first)
	}

	recordAttestationCheck(r, first, "fail")
	awaitAttestationCheck(r, client, first, "no", "fail")
	testFailed := tester.submit(t, client, report.Facts{Summary: "The test fails on the first change.", Commit: first, Verdict: "fail", Body: "{}"})
	tester.worker.endTurn()
	if moved := testwait.Holds(3*time.Second, 100*time.Millisecond, func() bool {
		snapshot := view()
		return typedPlanSlot(t, snapshot, "implementer").Attempt != implemented.Run || len(taskAttempts(snapshot, "implementer")) != 1
	}); moved {
		t.Fatalf("the implementation returned at the first failure while the review still owed its report: %+v",
			taskAttempts(view(), "implementer"))
	}
	open := view()
	if len(open.FailureRounds) != 1 || !slices.Contains(open.FailureRounds[0].Members, reviewer.start.Run) ||
		!slices.Contains(open.FailureRounds[0].Failed, implemented.Run) {
		t.Fatalf("after the test failed, the rounds are %+v: want one round that fails %s and waits for the review %s",
			open.FailureRounds, implemented.Run, reviewer.start.Run)
	}
	acceptanceHeld("after the first failure")

	reviewFailed := reviewer.submit(t, client, report.Facts{Summary: "The review finds a missing case.", Commit: first, Verdict: "fail", Body: "{}"})
	reviewer.worker.endTurn()
	repair := takeAttestationTask(r, client, "implementer", claim.RoleImplementer, "", 0)
	returned := implementerAttempts("after both findings", 2)
	again := attestationAttempt(t, view(), repair.start.Run)
	if again.Previous != implemented.Run || !slices.Contains(again.Findings, testFailed.ID) || !slices.Contains(again.Findings, reviewFailed.ID) {
		t.Fatalf("the returned implementation %+v does not carry both findings %s and %s of %s: attempts %+v",
			again, testFailed.ID, reviewFailed.ID, implemented.Run, returned)
	}
	for _, finding := range []string{testFailed.Facts.Summary, reviewFailed.Facts.Summary} {
		if !strings.Contains(repair.message, finding) {
			t.Fatalf("the implementation's return lacks the finding %q: %q", finding, repair.message)
		}
	}

	second := r.repo.Commit(t, "default-work", map[string]string{"work.txt": "repaired change\n"}, "Repair the change")
	moveAttestationPull(r, provider, pull, first, second)
	recordAttestationCheck(r, second, "pass")
	awaitAttestationCheck(r, client, second, "yes", "")
	repaired := repair.submit(t, client, report.Facts{Summary: "Repaired the change.", Commit: second, Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: liveRepo, Number: pull}})
	repair.worker.endTurn()

	retest := takeAttestationTask(r, client, "tester", claim.RoleTester, second, 0)
	review := takeAttestationTask(r, client, "reviewer", claim.RoleReviewer, second, pull)
	for _, check := range []attestationTask{retest, review} {
		requireAttestationInputs(t, view(), check.start.Run, []dispatch.WorkflowInput{{Attempt: repaired.Run, Attests: true}})
	}
	testPassed := retest.submit(t, client, report.Facts{Summary: "The new work passes its test.", Commit: second, Verdict: "pass", Body: "{}"})
	retest.worker.endTurn()
	requireAttestationResult(t, view(), "tester", testPassed)
	acceptanceHeld("after the test passed while the review is held")
	if started := testwait.Holds(2*time.Second, 100*time.Millisecond, func() bool {
		return len(taskAttempts(view(), "acceptance")) != 0
	}); started {
		t.Fatalf("acceptance started on the test's pass alone, with the review held: %+v", taskAttempts(view(), "acceptance"))
	}

	reviewPassed := review.submit(t, client, report.Facts{Summary: "The new work passes its review.", Commit: second, Verdict: "pass", Body: "{}"})
	review.worker.endTurn()
	requireAttestationResult(t, view(), "reviewer", reviewPassed)
	accept := takeAttestationTask(r, client, "acceptance", "acceptance", "", 0)
	if accept.worker.token != r.token(claim.RoleArchitect) {
		t.Fatalf("acceptance went to %s, want the architect", accept.worker.token)
	}
	requireAttestationInputs(t, view(), accept.start.Run, []dispatch.WorkflowInput{{Attempt: testPassed.Run}, {Attempt: reviewPassed.Run}})
	for _, current := range []report.Receipt{testPassed, reviewPassed} {
		briefParagraphWith(t, accept.message, current.Facts.Summary, current.ID, current.Run)
	}
	for _, earlier := range []report.Receipt{testFailed, reviewFailed} {
		if strings.Contains(accept.message, earlier.ID) || strings.Contains(accept.message, earlier.Facts.Summary) {
			t.Fatalf("the acceptance brief names the earlier failure %s (%q): %q", earlier.ID, earlier.Facts.Summary, accept.message)
		}
	}
	implementerAttempts("after acceptance started", 2)
}
