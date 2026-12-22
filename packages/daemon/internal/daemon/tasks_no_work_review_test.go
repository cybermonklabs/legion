package daemon

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// Without work of its own or from another task, the reviewer finishes on its verdict. A fail
// moves on to the owner with the report: there is no implementation to return or attest.
func TestRegisteredNoWorkReviewFinishesOnItsVerdict(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, verdict string }{
		{"approve", "pass"},
		{"changes", "fail"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newOwnerStepsRig(t, newLiveProofOn(t, workflowNATS(t)), startScratchDispatchOn(t, scratchDispatchOptions{}), 1, config.Project{})
			r.givePlan("tester", "reviewer", "acceptance:owner")
			r.openGate(phase.Testing)
			r.assertNoWorkTaskHasNoBranch("a")
			r.work(claim.RoleTester, "test", api.HandoffCompleteRequest{Summary: "Tested the starting state", Verdict: "pass", Commit: stepRecordsHead}, phase.Reviewing)

			reviewer := r.worker(claim.RoleReviewer)
			reviewer.take()
			report := handoffReport(r.key, reviewer.session, "review")
			if status, body := r.complete(reviewer, api.HandoffCompleteRequest{Summary: "Reviewed the starting state", Verdict: tc.verdict, Report: report}); status != http.StatusOK {
				t.Fatalf("the reviewer's %s completion = %d %s, want 200", tc.verdict, status, body)
			}
			reviewer.endTurn()
			r.waitPhase(phase.Accepting)

			handoff, err := r.handoffRecorded(r.key, "review", reviewer.session, report)
			if err != nil {
				t.Fatal(err)
			}
			if row := r.phaseOf(claim.RoleReviewer); !row.Completed() || row.Verdict != tc.verdict || row.HandoffRecord != handoff.ID {
				t.Fatalf("the reviewer's row = %+v, want a completed %s verdict with handoff %s", row, tc.verdict, handoff.ID)
			}
			notice := r.waitArchitectNotices(r.key, string(record.OwnerStepNotice), 1)[0]
			if task := string(notice.Payload); !strings.Contains(task, report) || !strings.Contains(task, "Reviewer's verdict: "+tc.verdict) {
				t.Fatalf("the owner's acceptance task = %q, want the reviewer's %s verdict and report %q", task, tc.verdict, report)
			}

			if into := r.signOff(r.key); into != phase.Verifying && into != phase.Done {
				t.Fatalf("the owner's sign-off moved %s into %s, want verifying or done", r.key, into)
			}
			r.waitPhase(phase.Done)
			if starts := r.stepStarts(); slices.ContainsFunc(starts, func(start string) bool {
				return strings.Contains(start, " retro ") || strings.Contains(start, " merge ")
			}) {
				t.Errorf("step starts = %v, want no merge or retro", starts)
			}
			if launches := r.launchesOfRole(claim.RoleMerger); len(launches) != 0 {
				t.Errorf("merger launches = %v, want none", launches)
			}
			var pulls, attestations, pass int
			if err := r.st.Pool().QueryRow(t.Context(), `select
				(select count(*) from pull_requests where issue = $1),
				(select count(*) from task_attestations where issue = $1),
				(select pass from plan_tasks where issue = $1 and task = 'a' and generation = (select generation from issues where key = $1))`, r.key).
				Scan(&pulls, &attestations, &pass); err != nil {
				t.Fatal(err)
			}
			if pulls != 0 || attestations != 0 || pass != 0 {
				t.Errorf("pull requests = %d, attestations = %d, returns = %d, want none", pulls, attestations, pass)
			}
			if issue := recordOf(t, r.st.Pool(), r.records, r.key); issue.ClosedOnChecksAt == nil || issue.Merge.Merged() {
				t.Errorf("%s closed on its checks at %v, merge %+v; want a close on checks with no merge", r.key, issue.ClosedOnChecksAt, issue.Merge)
			}
		})
	}
}

func TestRegisteredNoWorkTesterFailureReachesOwnerAcceptance(t *testing.T) {
	t.Parallel()
	r := newOwnerStepsRig(t, newLiveProofOn(t, workflowNATS(t)), startScratchDispatchOn(t, scratchDispatchOptions{}), 1, config.Project{})
	r.givePlan("tester", "acceptance:owner")
	r.openGate(phase.Testing)
	r.assertNoWorkTaskHasNoBranch("a")

	tester := r.worker(claim.RoleTester)
	tester.take()
	r.document("test-failure.md", "# Failing acceptance check\n\nThe starting state lacks the required result.\n")
	ref := "dispatch://" + r.key + "/artifact/test-failure-md"
	report := fmt.Sprintf(`{
  "schemaVersion": 1,
  "phase": "test",
  "issue": %q,
  "summary": "The starting state failed the check",
  "evidence": %q
}`, r.key, ref)
	if status, body := r.complete(tester, api.HandoffCompleteRequest{
		Summary: "The starting state failed the check", Verdict: "fail", Commit: stepRecordsHead, Report: report,
	}); status != http.StatusOK {
		t.Fatalf("the tester's failure completion = %d %s, want 200", status, body)
	}
	tester.endTurn()
	r.waitPhase(phase.Accepting)

	if _, err := r.handoffRecorded(r.key, "test", tester.session, report); err != nil {
		t.Fatal(err)
	}
	notice := r.waitArchitectNotices(r.key, string(record.OwnerStepNotice), 1)[0]
	if task := string(notice.Payload); !strings.Contains(task, "\n"+report+"\n") || !strings.Contains(task, "Tester's verdict: fail.") {
		t.Fatalf("the owner's acceptance task = %q, want the tester's failure and exact report %q", task, report)
	}
	r.waitSteps("the failed tester run", func(read stepRecordsRead) error {
		run := read.find("step", 1, 1)
		if run.EndedAt == nil || run.Result != "failed" || run.ReturnedTo != nil {
			return fmt.Errorf("the tester's run = %+v, want it ended failed without a return", run)
		}
		return nil
	})

	if into := r.signOff(r.key); into != phase.Verifying && into != phase.Done {
		t.Fatalf("the owner's sign-off moved %s into %s, want verifying or done", r.key, into)
	}
	r.waitPhase(phase.Done)
	var testerStarts int
	starts := r.stepStarts()
	for _, start := range starts {
		if strings.HasPrefix(start, "a step 1 starts ") {
			testerStarts++
		}
	}
	if launches := r.launchesOfRole(claim.RoleTester); testerStarts != 1 || len(launches) != 1 {
		t.Errorf("step starts = %v, tester launches = %v, want one tester start and launch", starts, launches)
	}
	if issue := recordOf(t, r.st.Pool(), r.records, r.key); issue.ClosedOnChecksAt == nil || issue.Merge.Merged() {
		t.Errorf("%s closed on its checks at %v, merge %+v; want a close on checks with no merge", r.key, issue.ClosedOnChecksAt, issue.Merge)
	}
}

func TestRegisteredPullRequestReviewStillUsesItsGitHubDecision(t *testing.T) {
	t.Parallel()
	r := newOwnerStepsRig(t, newLiveProofOn(t, workflowNATS(t)), startScratchDispatchOn(t, scratchDispatchOptions{}), 1, config.Project{})
	r.givePlan("implementer", "reviewer", "acceptance:owner")
	r.openGate(phase.Implementing)
	r.runStep("implementer", answerPass, phase.Reviewing)

	reviewer := r.worker(claim.RoleReviewer)
	reviewer.take()
	status, body := r.complete(reviewer, api.HandoffCompleteRequest{
		Summary: "Reviewed the pull request", Verdict: "pass", Commit: stepRecordsHead, Report: handoffReport(r.key, reviewer.session, "review"),
	})
	if status != http.StatusBadRequest || !strings.Contains(body, "VERDICT_ROLE_FORBIDDEN") {
		t.Fatalf("a verdict for a pull request review = %d %s, want 400 VERDICT_ROLE_FORBIDDEN", status, body)
	}
	if got := r.d.state().Issues[r.key].Phase; got != phase.Reviewing {
		t.Fatalf("the refused verdict moved %s into %s, want reviewing", r.key, got)
	}
	r.approve(reviewer, r.number)
	reviewer.endTurn()
	r.waitPhase(phase.Accepting)
}
