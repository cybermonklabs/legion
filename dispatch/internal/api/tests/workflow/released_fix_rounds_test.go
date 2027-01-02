//go:build testhooks

package workflow_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/workflowstore"
	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
)

func TestAReleasedProducerKeepsTheLiveMergersAcceptedReturn(t *testing.T) {
	t.Parallel()
	m := newBoundMergerFixture(t)
	m.publish("no", "fail", "failure")
	m.requireHeldFailure(t)
	receipt := m.ReportFor(t, m.merger, m.binding, m.mergerWorker, m.returnFacts(t))
	before := m.Workflow(t)
	work := apitest.TaskAttemptIn(t, before, m.work)
	if work.Report == nil || len(before.FailureRounds) != 1 || len(before.CIFailures) != 1 {
		t.Fatalf("want the producer report, one failure round and one pending check: work=%+v rounds=%+v failures=%+v",
			work, before.FailureRounds, before.CIFailures)
	}
	round, pending := before.FailureRounds[0], before.CIFailures[0]
	if !slices.Equal(round.Failed, []string{m.work}) || !slices.Contains(round.Reports, receipt.ID) ||
		pending.Round != round.ID || pending.Source != m.work || pending.Check != "startup" || pending.Fix != "" {
		t.Fatalf("the accepted merger report %s did not leave a pending failure: round=%+v check=%+v", receipt.ID, round, pending)
	}

	m.openTask(t, m.closeTask(t, m.work))
	released, err := workflowstore.ReadTaskWorkflow(t.Context(), m.Database.Pool, m.Issue.Key)
	if err != nil {
		t.Fatal(err)
	}
	slot := released.Slot(work.TaskKey)
	kept := released.TaskResultAttempt(slot)
	if slot == nil || slot.ClosedAt != nil || slot.Attempt != "" || kept == nil || kept.ID != work.ID ||
		kept.Report == nil || kept.Report.ID != work.Report.ID {
		t.Fatalf("releasing the producer erased its result %s while the merger still held it: slot=%+v result=%+v", work.ID, slot, kept)
	}
	if len(released.FailureRounds) != 1 || released.FailureRounds[0].ID != round.ID ||
		!slices.Contains(released.FailureRounds[0].Reports, receipt.ID) || len(released.CIFailures) != 1 ||
		released.CIFailures[0].Round != round.ID || released.CIFailures[0].Fix != "" ||
		slices.ContainsFunc(released.Attempts, func(a workflowstore.TaskAttempt) bool { return a.Previous == m.work }) {
		t.Fatalf("releasing work while the merger ran changed round %s or started a fix: rounds=%+v failures=%+v",
			round.ID, released.FailureRounds, released.CIFailures)
	}
	m.requireLiveMergerHoldingWork(t, *released)
	if slot.Ready {
		t.Fatalf("the released producer's task became ready while the merger still holds it: %+v", slot)
	}

	m.recordMergerEnd(t, time.Now().UTC())
	fix := m.requireReadyForOneFix(t)
	if !slices.Contains(fix.Findings, receipt.ID) {
		t.Fatalf("released fix %s omitted merger receipt %s: %v", fix.ID, receipt.ID, fix.Findings)
	}
	taken := m.Take(t, "work", m.Team)
	m.requireTakeHoldsTheFix(t, fix, taken)
	w := m.Workflow(t)
	if failure := w.CIFailures[0]; failure.Round != round.ID || failure.Repository != pending.Repository ||
		failure.Head != pending.Head || failure.Check != pending.Check || failure.Serial != pending.Serial {
		t.Fatalf("the Take changed the accepted check failure: before=%+v after=%+v", pending, failure)
	}
}

// TestATakenFixThatChangesNothingIsKnownAsTheFix passes reviewed work on the settlement pull
// request at TaskWorkflowHead. The daemon releases the work's task, and the required check
// "CI / Startup" then fails at that head, so the failure starts the work's one fix and the release
// leaves it to the next take. The team takes the task, and the taken fix reports a pass at the
// unchanged head while the check still fails there. The fix is the failure's fix, so the issue's
// architect is told once that the CI fix reported no change, and the review's pass of the work
// stands, because the fix passed at the same commit. In the control, the daemon takes the grouped
// Return while the team holds the task, and the fix reports the same pass.
func TestATakenFixThatChangesNothingIsKnownAsTheFix(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		released bool
	}{
		{name: "the released fix is taken", released: true},
		{name: "control: the team holds the fix"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := reviewedWorkAt(t, apitest.TaskWorkflowHead, "")
			const architect = "session-unchanged-fix-architect"
			apitest.WantStatus(t, "record the issue's architect", m.Call(t, http.MethodPut, "/role-holder-session-set", m.Daemon,
				map[string]any{"holders": []map[string]string{{"role": "architect", "session": architect}}}), http.StatusOK)
			var fix string
			if tc.released {
				m.openTask(t, m.closeTask(t, m.work))
				m.publish("no", "fail", "failure")
				released := m.requireReadyForOneFix(t)
				fix = m.Take(t, "work", m.Team)
				m.requireTakeHoldsTheFix(t, released, fix)
			} else {
				m.publish("no", "fail", "failure")
				work := apitest.TaskAttemptIn(t, m.Workflow(t), m.work)
				fix = m.TaskWorkflowRig.TakeReturned(t, "work", architect, *work.Report, nil, "startup")
				m.requireOneFixStarted(t)
			}
			implementer := m.Worker(t, "session-unchanged-fix")
			receipt := m.ReportFor(t, fix, m.ConfirmAt(t, fix, implementer, apitest.TaskWorkflowHead), implementer,
				report.Facts{Summary: "Inspected the failure without changing the work", Commit: apitest.TaskWorkflowHead, Body: "{}"})
			var told []taskCIDelivery
			for _, notice := range taskCIFailureDeliveries(t, m.TaskSettlementFixture) {
				if strings.HasPrefix(notice.Body, "The CI fix reported no change.") {
					told = append(told, notice)
				}
			}
			if len(told) != 1 || told[0].Target != "session:"+architect || !strings.Contains(told[0].Body, receipt.ID) ||
				!strings.Contains(told[0].Body, apitest.TaskWorkflowHead) {
				t.Errorf("the fix %s passed at the unchanged head while startup still fails there; want one notice to the architect that it reported no change, got %+v", fix, told)
			}
			if review := apitest.TaskAttemptIn(t, m.Workflow(t), m.review); !review.PassStands {
				t.Errorf("the review's pass of the work %s fell after the fix %s passed at the unchanged head: %+v", m.work, fix, review)
			}
		})
	}
}

// TestASecondFailedCheckBeforeTheTakeGoesToTheReleasedFix passes reviewed work on the settlement
// pull request at TaskWorkflowHead, with two required checks there: "CI / Startup" and
// "CI / lint". The daemon releases the work's task, and startup fails, so the failure starts the
// work's one fix and the release leaves it to the next take. Before the take, lint fails at the
// same head. That failure is recorded at once on the same released fix, and the take holds the fix
// of both. In the control, the daemon takes the grouped Return for startup while the team holds
// the task, and the lint failure joins that fix.
func TestASecondFailedCheckBeforeTheTakeGoesToTheReleasedFix(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		released bool
	}{
		{name: "lint fails between the release of the fix and its take", released: true},
		{name: "control: lint fails while the team holds the fix"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := reviewedWorkOn(t, []string{"lint"}, apitest.TaskWorkflowHead, "")
			failed, passed := ciState{"no", "fail", "failure"}, ciState{"yes", "", "success"}
			if tc.released {
				m.openTask(t, m.closeTask(t, m.work))
			}
			m.publishStates(apitest.TaskWorkflowHead, map[string]ciState{"startup": failed, "lint": passed})
			var fix string
			if tc.released {
				fix = m.requireReadyForOneFix(t).ID
			} else {
				m.returnHeldWork(t, nil, "startup")
				m.requireOneFixStarted(t)
				fix = apitest.TaskSlotIn(t, m.Workflow(t), "work").Attempt
			}
			m.publishStates(apitest.TaskWorkflowHead, map[string]ciState{"startup": failed, "lint": failed})
			m.requireFailuresOn(t, fix, "after lint failed")
			if tc.released {
				m.requireFailuresOn(t, m.Take(t, "work", m.Team), "after the take")
			}
		})
	}
}

func (m boundMergerFixture) requireFailuresOn(t *testing.T, fix, when string) {
	t.Helper()
	w := m.Workflow(t)
	var checks []string
	for _, failure := range w.CIFailures {
		if failure.Source == m.work && failure.Fix == fix && failure.Head == apitest.TaskWorkflowHead {
			checks = append(checks, failure.Check)
		}
	}
	slices.Sort(checks)
	if !slices.Equal(checks, []string{"lint", "startup"}) || len(w.CIFailures) != 2 {
		t.Fatalf("%s, the failures of the work at %s on its fix %s name %v, want lint and startup: %+v",
			when, apitest.TaskWorkflowHead, fix, checks, w.CIFailures)
	}
	if fixes := slices.DeleteFunc(slices.Clone(w.Attempts), func(a workflowstore.TaskAttempt) bool { return a.Previous != m.work }); len(fixes) != 1 {
		t.Fatalf("%s, the work's failures started %d fixes, want one: %+v", when, len(fixes), fixes)
	}
}

// TestAReleasedReviewersNextAttemptEndsTheRound passes work on the settlement pull request at
// TaskWorkflowHead while its reviewer runs. The required check "CI / Startup" fails there. The
// daemon takes the grouped Return, and the failure round waits for the reviewer. The daemon then
// releases the reviewer's task. The fix repairs the work at a new head, and the reviewer's next
// attempt reviews that repair and passes with its checks. That attempt takes the released
// reviewer's place in the round, so the round ends. Each row keeps the fix in one way: the team
// holds it, or the daemon releases the work's task too and the team takes the fix again. The
// control releases the reviewer before the check fails, so it is never in the round.
func TestAReleasedReviewersNextAttemptEndsTheRound(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                  string
		releasedFix, reviewer bool
	}{
		{name: "the team holds the fix"},
		{name: "the fix is released and taken", releasedFix: true},
		{name: "control: the reviewer is released before the check fails", reviewer: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m, reviewBinding := workWithARunningReview(t)
			releaseReviewer := func() {
				t.Helper()
				m.openTaskEnding(t, m.closeTask(t, m.review), map[string]string{m.review: reviewBinding})
			}
			if tc.reviewer {
				releaseReviewer()
			}
			m.publish("no", "fail", "failure")
			m.returnHeldWork(t, nil, "startup")
			m.requireOneFixStarted(t)
			fix := apitest.TaskSlotIn(t, m.Workflow(t), "work").Attempt
			if !tc.reviewer {
				if w := m.Workflow(t); !slices.ContainsFunc(w.FailureRounds, func(r workflowstore.TaskFailureRound) bool {
					return slices.Contains(r.Members, m.review) && slices.Contains(r.Failed, m.work)
				}) {
					t.Fatalf("UNKNOWN: the running reviewer %s is not a member of the work's failure round: %+v", m.review, w.FailureRounds)
				}
				releaseReviewer()
			}
			if tc.releasedFix {
				m.openTask(t, m.closeTask(t, fix))
				fix = m.Take(t, "work", m.Team)
			}
			head := apitest.LifecycleNextHead
			m.observeHead(t, head)
			implementer := m.Worker(t, "session-round-fix")
			m.ReportFor(t, fix, m.ConfirmAt(t, fix, implementer, head), implementer,
				report.Facts{Summary: "Repaired the startup banner", Commit: head, Body: "{}"})
			next := m.Take(t, "review", m.Team)
			if inputs := apitest.TaskAttemptIn(t, m.Workflow(t), next).Inputs; !slices.ContainsFunc(inputs, func(in workflowstore.AttemptInput) bool {
				return in.Attests && in.Attempt == fix
			}) {
				t.Fatalf("UNKNOWN: the reviewer's next attempt %s does not attest the repair %s: %+v", next, fix, inputs)
			}
			reviewer := m.Worker(t, "session-round-next-reviewer")
			m.ReportFor(t, next, m.ConfirmAt(t, next, reviewer, head), reviewer,
				report.Facts{Summary: "Review pass", Verdict: "pass", Commit: head, Body: "{}"})
			m.publishHead(head, "yes", "", "success")
			if w := m.Workflow(t); slices.ContainsFunc(w.FailureRounds, func(round workflowstore.TaskFailureRound) bool {
				return slices.Contains(round.Failed, m.work) || slices.Contains(round.Members, fix) || slices.Contains(round.Members, next)
			}) {
				t.Fatalf("the reviewer's next attempt %s passed the repair %s and the work's failure round is still open: %+v", next, fix, w.FailureRounds)
			}
		})
	}
}

func workWithARunningReview(t *testing.T) (boundMergerFixture, string) {
	t.Helper()
	f := testserver.NewTaskSettlementFixture(t,
		map[string]any{"id": "work", "role": "implementer", "merges": true},
		map[string]any{"id": "review", "role": "reviewer", "attests": []string{"work"}})
	testserver.SetDefaultRepository(t, f.Handler, core.LegionProjectOfForTest(f.Issue.Key), apitest.SettlementRepo)
	m := checkedSettlement(t, f)
	m.work = f.Take(t, "work", f.Team)
	implementer := f.Worker(t, "session-round-implementer")
	m.workBinding = f.ConfirmAt(t, m.work, implementer, apitest.TaskWorkflowHead)
	f.ReportFor(t, m.work, m.workBinding, implementer,
		report.Facts{Summary: "Print the service name at startup", Commit: apitest.TaskWorkflowHead, Body: "{}"})
	m.review = f.Take(t, "review", f.Team)
	return m, f.ConfirmAt(t, m.review, f.Worker(t, "session-round-reviewer"), apitest.TaskWorkflowHead)
}

// TestTheOpenOfARenamedTaskThatStartsItsFixGivesOneEvent passes work on the settlement pull
// request at TaskWorkflowHead. The daemon closes the work's task, and the required check
// "CI / Startup" fails while the task is closed, so no fix starts. A plan then renames the task
// and keeps its block, so the task is the same. The daemon opens the task, and the open starts the
// work's fix. The open appends one task changed event, with the task's new name, and none with its
// old name. The control opens the task without the rename.
func TestTheOpenOfARenamedTaskThatStartsItsFixGivesOneEvent(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		renamed bool
	}{
		{name: "the plan renamed the closed task", renamed: true},
		{name: "control: the task keeps its name"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const block = "b-renamed-work"
			f := testserver.NewTaskSettlementFixture(t, map[string]any{"id": "work", "block_id": block, "role": "implementer", "merges": true})
			testserver.SetDefaultRepository(t, f.Handler, core.LegionProjectOfForTest(f.Issue.Key), apitest.SettlementRepo)
			m := checkedSettlement(t, f)
			m.work = apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "take the work by its block",
				f.Call(t, http.MethodPost, "/tasks/"+block+"/take", f.Daemon, apitest.TakeTaskBody(f.Team, uuid.NewString(), f.Revision(t, "work"))),
				http.StatusOK)).Attempt
			implementer := f.Worker(t, "session-renamed-implementer")
			m.workBinding = f.ConfirmAt(t, m.work, implementer, apitest.TaskWorkflowHead)
			f.ReportFor(t, m.work, m.workBinding, implementer,
				report.Facts{Summary: "Print the service name at startup", Commit: apitest.TaskWorkflowHead, Body: "{}"})
			m.publish("yes", "", "success")
			closed := m.closeTask(t, m.work)
			m.publish("no", "fail", "failure")
			m.requireNoFix(t, "while the work's task is closed")
			name := "work"
			if tc.renamed {
				name = "renamed-work"
				apitest.WantStatus(t, "rename the closed task and keep its block", m.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), m.Daemon,
					map[string]any{"source": "default", "generation": 2, "tasks": []map[string]any{
						{"id": name, "block_id": block, "role": "implementer", "merges": true}}}), http.StatusOK)
			}
			before := m.lastSeq(t)
			m.openTask(t, closed)
			if w := m.Workflow(t); len(w.CIFailures) != 1 || w.CIFailures[0].Source != m.work || w.CIFailures[0].Check != "startup" {
				t.Fatalf("UNKNOWN: the open of the task started no fix of the failed check: %+v", w.CIFailures)
			}
			if changed := m.taskChangedSince(t, before, name); changed != 1 {
				t.Errorf("the open appended %d task changed events for %s, want one", changed, name)
			}
			if tc.renamed {
				if old := m.taskChangedSince(t, before, "work"); old != 0 {
					t.Errorf("the open appended %d task changed events under the task's old name work, want none", old)
				}
			}
		})
	}
}
