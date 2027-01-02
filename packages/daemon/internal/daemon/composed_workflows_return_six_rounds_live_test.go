//go:build e2e

package daemon

import (
	"fmt"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	returnSixRoundsReturn = 10 * time.Second
	returnSixRoundsNotice = 10 * time.Second
	returnSixRoundsBefore = "Fixture delivery before the third review failure"
	returnSixRoundsAfter  = "Fixture delivery after the third return and fresh check launches"
)

//nolint:paralleltest // Each part owns its live Dispatch server, daemon and evidence directory.
func TestComposedWorkflowReturnSixRoundsLive(t *testing.T) {
	cases := map[string]func(*testing.T){
		"six-rounds-coordination": func(t *testing.T) { testReturnSixRoundsUntil(t, "six-rounds-coordination", 4) },
		"six-rounds-final":        func(t *testing.T) { testReturnSixRoundsUntil(t, "six-rounds-final", 6) },
	}
	selected := os.Getenv("LEGION_E2E_COMPOSED_CASES")
	if cases[selected] == nil {
		t.Skip("select six-rounds-coordination or six-rounds-final in LEGION_E2E_COMPOSED_CASES: bazel test " +
			"//packages/daemon/internal/daemon:composed_return_six_rounds_coordination_test or :composed_return_six_rounds_final_test")
	}
	t.Run(selected, cases[selected])
}

func testReturnSixRoundsUntil(t *testing.T, name string, last int) {
	notices := newNoticeListener()
	r, outbox := newReturnLifecycleOnItsOutbox(t, name, notices)
	pull := r.openPull()
	workTask := composedOutsideTask("work")
	workTask["repository"], workTask["pull_request"] = composedSourceRepo, pull.number
	r.selectTasks(workTask, returnLifecycleAttester("test", "tester", "work"), returnLifecycleAttester("review", "reviewer", "work"))
	work := r.start("work", claim.RoleImplementer)
	var tester, reviewer composedWorker
	var beforeNotices []listenerPublish
	for round := 1; round <= last; round++ {
		implementation := r.workReport(work, pull, fmt.Sprintf("Propose implementation round %d", round), round < last)
		if round == 1 {
			tester = r.start("test", claim.RoleTester)
			reviewer = r.start("review", claim.RoleReviewer)
		} else {
			tester, reviewer = r.nextWorkerDelivery(tester), r.nextWorkerDelivery(reviewer)
			r.observeStart("test", tester.start)
			r.observeStart("review", reviewer.start)
		}
		r.requireChecker(tester, implementation, pull)
		r.requireChecker(reviewer, implementation, pull)
		r.requireCoordination(tester.start, round-1)
		r.requireCoordination(reviewer.start, round-1)
		if last == 4 && round == 3 {
			beforeNotices = r.wokenNoticeBoundary(outbox, notices, returnSixRoundsBefore)
		}
		if last == 4 && round == 4 {
			afterNotices := r.wokenNoticeBoundary(outbox, notices, returnSixRoundsAfter)
			r.requireNoCountNotice(beforeNotices, afterNotices, returnSixRoundsBefore, returnSixRoundsAfter)
			view := r.snapshot("work-goes-on-after-the-third-return")
			for id, held := range map[string]string{"work": work.start.Attempt, "test": tester.start.Attempt, "review": reviewer.start.Attempt} {
				if slot := typedPlanSlot(t, view, id); slot.Cancelled || slot.ClosedAt != nil || slot.Attempt != held {
					t.Fatalf("%s stopped after the third failed round: slot %+v, want attempt %s still held", id, slot, held)
				}
			}
			r.requireReturnCount(view, "work", 3)
			break
		}

		reviewVerdict, testVerdict := "pass", "pass"
		if round <= 3 {
			reviewVerdict = "fail"
		} else if round <= 5 {
			testVerdict = "fail"
		}
		review := r.submit(reviewer, composedWorkerReportInput{AwaitNextTask: round < 6,
			Facts: report.Facts{Summary: fmt.Sprintf("Review round %d: %s", round, reviewVerdict), Commit: pull.head,
				Verdict: reviewVerdict, Body: `{"finding":"Review of the proposed widget"}`}})
		if reviewVerdict == "fail" {
			r.requireDecision(review, "fail", 0)
		}
		serial := r.recordCheck(pull.head, testVerdict)
		tested := r.submit(tester, composedWorkerReportInput{AwaitNextTask: round < 6,
			Facts: report.Facts{Summary: fmt.Sprintf("Independent test round %d: %s", round, testVerdict), Commit: pull.head,
				Body: `{"finding":"Behavior of the widget on the assigned revision"}`}})
		if testVerdict == "fail" {
			r.requireDecision(tested, "fail", serial)
		}
		if round == 6 {
			r.requireDecision(review, "pass", 0)
			final := r.requireDecision(tested, "pass", serial)
			r.requireReturnCount(final, "work", 5)
			r.requireReturnCount(final, "test", 0)
			r.requireReturnCount(final, "review", 0)
			break
		}
		finding := review
		if testVerdict == "fail" {
			finding = tested
		}
		work = r.returnWithin(returnSixRoundsReturn, "work", work, finding, round)
		r.requireCoordination(work.start, round)
		pull = r.correctPull(pull, round)
	}
	r.finish(r.starts, r.reports)
}

func newReturnLifecycleOnItsOutbox(t *testing.T, name string, notices *noticeListener) (*returnLifecycle, record.Store) {
	t.Helper()
	github := new(swapPullGitHub)
	f := newComposedOutsideWithGitHub(t, "return-"+name, github.serve)
	server := httptest.NewServer(notices)
	t.Cleanup(server.Close)
	f.home.cfg.EnvoyURL = server.URL
	issue := f.issue(f.home, "Workflow return: "+name, "backlog", "")
	r := &returnLifecycle{composedOutside: f, issue: issue.Key, main: f.gitHome.Head(t, "main"), listener: f.deliveryListener()}
	r.snapshots = observeSwapPullSnapshot(t, f, issue.Key)
	verification := f.home.uploadDocument(r.issue, "verification.md", `:::check{#`+returnLifecycleCheck+` when="before_merge" surface="cli" run="check the selected revision" negative_control="The broken input fails this check."}
The selected revision passes the independent test.
:::
`)
	f.home.approve(verification)
	f.workerRuntimes[f.home].ScriptPodRepository(f.home.architectToken(r.issue), composedSourceRepo)
	var outbox atomic.Pointer[record.Store]
	tune := f.home.tune
	f.home.tune = func(o *overrides) {
		if tune != nil {
			tune(o)
		}
		o.workflowRecords = func(records record.Store) { outbox.Store(&records) }
	}
	f.home.boot()
	records := outbox.Load()
	if records == nil {
		t.Fatal("UNKNOWN: the daemon did not hand over the record store its outbox wakes on")
	}
	f.admitWithApprovedSpec(f.home, issue)
	owner := f.home.architects[r.issue]
	notices.holds(string(owner.launch.Claim), owner.session)
	r.prompts = tapReturnLifecyclePrompts(t, f.streams[f.home])
	return r, *records
}

func (r *returnLifecycle) wokenNoticeBoundary(outbox record.Store, listener *noticeListener, marker string) []listenerPublish {
	t := r.t
	t.Helper()
	architect := r.home.architectToken(r.issue)
	topic := notify.RoleTopicPrefix + string(architect)
	row := mustOutboxRow(t, r.issue, record.RoleMessage{Role: string(architect), Body: marker}, time.Now())
	enqueueOutbox(t, r.home.pool, outbox, row)
	var observed []listenerPublish
	testwait.WithinPolling(t, returnSixRoundsNotice, testwait.Poll, "the architect's listener to accept "+marker, func() bool {
		observed = listener.acceptedOn(topic)
		return slices.ContainsFunc(observed, func(m listenerPublish) bool { return m.Message == marker && m.DedupeKey != "" })
	})
	composedCapture(t, r.name+"-architect-"+strings.ReplaceAll(marker, " ", "-")+".json", observed)
	return observed
}

func (r *returnLifecycle) returnWithin(bound time.Duration, id string, prior composedWorker, finding report.Receipt, count int) composedWorker {
	t := r.t
	t.Helper()
	testwait.WithinPolling(t, bound, testwait.Poll, "the return of "+id+" after report "+finding.ID, func() bool {
		return slices.ContainsFunc(r.snapshot("return-of-"+id+"-after-"+finding.ID).Attempts, func(a dispatch.WorkflowAttempt) bool {
			return a.Previous == prior.start.Attempt || a.Previous == finding.Run || slices.Contains(a.Findings, finding.ID)
		})
	})
	return r.firstReturn(id, prior, finding, count)
}
