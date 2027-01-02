package daemon

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestABootQueuesAReadOfTheReportOfEachGivenLaunch(t *testing.T) {
	t.Parallel()
	r := newPauseDaemonRig(t, nil)
	r.o.holdOutbox = func(row record.OutboxRow) bool { return row.Kind == record.OutboxKindReportRead }
	issue := r.issue(1)
	c := r.running(issue, claim.RoleImplementer, supervise.StateWorking)
	r.seed(r.root(issue, phase.Implementing), c)
	r.board.showWorkflow(issue, dispatch.WorkflowSnapshot{Issue: issue, Project: r.cfg.Project, Revision: 1, Open: true, Labeled: true,
		Status: "in_progress", Admission: dispatch.WorkflowAdmission{Eligible: true},
		Plan: &dispatch.WorkflowPlan{ID: "positional", Generation: 1, Source: "default", Tasks: []dispatch.WorkflowTask{{ID: "default"}}}})
	run := seedEntryRun(t, r.pool, issue, claim.RoleImplementer, record.RunEntry{Entry: 1, Task: "Implement the plan."}, time.Time{})
	launch := reportLaunch(c, run)
	launch.TaskContext = []byte(`{"phase":"implementing"}`)
	giveReportLaunch(t, r.pool, launch)
	r.boot()
	reads := r.count(`select count(*) from outbox where kind = $1 and issue = $2 and payload->>'run' = $3
		and coalesce((payload->>'launch')::bigint, 0) = $4 and coalesce(payload->>'receipt', '') = ''
		and not coalesce((payload->>'cancel')::boolean, false)`,
		string(record.OutboxKindReportRead), issue, run.Kept.ID, int64(launch.Launch))
	if reads != 1 {
		t.Fatalf("after boot the outbox holds %d reads of run %s's report for launch %d with no receipt, want one; outbox: %v",
			reads, run.Kept.ID, launch.Launch, r.outboxRows(issue))
	}
}

func TestABootedDaemonReplacesThePodOfAnExactlyRetiredReport(t *testing.T) {
	t.Parallel()
	r := newPauseDaemonRig(t, nil)
	issue := r.issue(1)
	opened := r.clock.Now().Add(-time.Minute)
	worker := inPodRound(r.running(issue, claim.RoleImplementer, supervise.StateIdle), opened)
	worker.UpdateReasons, worker.UpdateSignalledAt = requestedPodUpdateReasons, &opened
	pod := worker.Locator.Sandbox.PodUID
	r.seed(r.root(issue, phase.Implementing), worker)
	launch := recordsLaunchersTask(t, r.st, worker, issue)
	worker.ProcessEnded = supervise.EndedProcess{At: r.clock.Now(), Generation: worker.Generation, Incarnation: worker.Locator.Incarnation}
	worker.State, worker.Locator = supervise.StateQueued, nil
	if _, err := r.st.PutClaim(t.Context(), worker); err != nil {
		t.Fatal(err)
	}
	if err := r.st.RecordTaskProcessExit(t.Context(), launch); err != nil {
		t.Fatal(err)
	}
	refusal := runtime.ReportAuthorityRefusal{Claim: worker.Token, LauncherReportAuthorityRefusal: shimwire.LauncherReportAuthorityRefusal{
		Key: "saved-report", Issue: issue, Attempt: launch.Attempt, Launch: launch.Launch, BindingID: launch.BindingID,
	}}
	rt := &bootSavedReportRuntime{pauseRuntime: r.rt, pod: pod, refusal: refusal}
	r.o.runtime = fakeRuntime(rt, r.built).runtime
	r.o.holdOutbox = func(row record.OutboxRow) bool { return row.Issue == issue }
	showRetired := func(binding string) {
		r.board.showWorkflow(issue, dispatch.WorkflowSnapshot{Issue: issue, Project: r.cfg.Project, Revision: 1,
			Open: true, Labeled: true, Status: "in_progress", Admission: dispatch.WorkflowAdmission{Eligible: true},
			Attempts: []dispatch.WorkflowAttempt{{ID: launch.Attempt, TaskKey: launch.Task,
				Launches: []dispatch.WorkflowLaunch{{Number: launch.Launch, BindingID: binding, Retired: true}}}},
		})
	}
	showRetired("00000000-0000-4000-8000-000000000001")
	r.boot()
	path := "/api/v2/issues/" + issue + "/workflow"
	r.board.startCountingReads()

	reconcile := func() {
		t.Helper()
		held := len(r.rt.CallsOf("ReplaceIssuePodNotDue"))
		r.supervisor().wantPodRound(issue)
		testwait.Eventually(t, "the daemon to decide whether the saved report holds the pod", func() bool {
			return r.replacedPods(issue) > 0 || len(r.rt.CallsOf("ReplaceIssuePodNotDue")) > held
		})
	}
	reconcile()
	if got := r.replacedPods(issue); got != 0 {
		t.Fatalf("pod %s was replaced %d times with a retirement for another binding, want it kept", pod, got)
	}

	reads := r.board.pathReads(path)
	showRetired(launch.BindingID)
	reconcile()
	calls := r.rt.CallsOf("ReplaceIssuePod")
	if len(calls) != 1 || calls[0].Issue != issue || calls[0].PodUID != pod {
		t.Fatalf("replacements after Dispatch retired the report's exact launch binding = %+v, want one for %s pod %s (workflow reads since retirement: %d)",
			calls, issue, pod, r.board.pathReads(path)-reads)
	}
	if got, read := r.rt.Runtime.IssuePod(issue); !read || got != "" {
		t.Errorf("after replacement the runtime reports pod %q, known %t, want the original pod gone", got, read)
	}
	if got := r.board.pathReads(path) - reads; got == 0 {
		t.Errorf("the daemon made %d GET requests to %s after retirement, want at least one", got, path)
	} else {
		t.Logf("Dispatch workflow reads after exact retirement: %d, replacements of pod %s: %d", got, pod, len(calls))
	}
}

type bootSavedReportRuntime struct {
	*pauseRuntime
	pod     string
	refusal runtime.ReportAuthorityRefusal
}

func (r *bootSavedReportRuntime) UnsentReports(issue, pod string) runtime.UnsentReports {
	if issue != r.refusal.Issue || pod != r.pod {
		return runtime.UnsentReports{}
	}
	return runtime.UnsentReports{Count: 1, AuthorityRefusals: []runtime.ReportAuthorityRefusal{r.refusal}}
}
