package daemon

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// outsideWaitDispatch is Dispatch for a task of SOURCE-7 that the team of another issue works on.
type outsideWaitDispatch struct {
	dispatch.Client
	dispatch.TaskWorkflowClient
	dispatch.RunReports
	source, team dispatch.WorkflowSnapshot
	ended        []report.WaitEndReason
}

func (d *outsideWaitDispatch) WorkflowSnapshot(_ context.Context, issue string) (dispatch.WorkflowSnapshot, error) {
	if issue == d.team.Issue {
		return d.team, nil
	}
	return d.source, nil
}

func (d *outsideWaitDispatch) PutTaskPlan(context.Context, string, string, dispatch.TaskPlanWrite) (dispatch.WorkflowPlan, error) {
	return dispatch.WorkflowPlan{}, errors.New("nobody writes a plan here")
}

func (d *outsideWaitDispatch) TaskLaunchEligible(context.Context, claim.TaskLaunch, string, claim.TaskLaunchProof) (bool, error) {
	return true, nil
}

func (d *outsideWaitDispatch) ConfirmTaskLaunch(context.Context, string, string, uint64, report.Binding) (report.Confirmation, error) {
	return report.Confirmation{Placement: &report.Placement{Repository: *d.source.Repository, Workspace: "issue", PlaceKey: d.source.Issue},
		ReportWriteRoute: report.DurableWriteRoute}, nil
}

func (d *outsideWaitDispatch) RetireReportLaunch(_ context.Context, _, _ string, number uint64) (report.Retirement, error) {
	d.source.Attempts[0].Launches[number-1].Retired = true
	return report.Retirement{}, nil
}

func (d *outsideWaitDispatch) DeclareTaskWait(context.Context, string, string, report.TaskWaitDeclaration) (report.TaskWait, error) {
	return report.TaskWait{}, errors.New("nobody declares a wait here")
}

func (d *outsideWaitDispatch) EndTaskWait(_ context.Context, issue, id string, end report.TaskWaitEnd) (report.TaskWait, error) {
	if issue != d.source.Issue || id != deadWaitID {
		return report.TaskWait{}, fmt.Errorf("unexpected end of the wait %s of %s", id, issue)
	}
	held := *d.source.People.Waits[0].TaskWait
	at := time.Now().UTC()
	held.EndedAt, held.Current, held.EndReason = &at, false, end.EndReason
	d.source.People = &dispatch.WorkflowPeople{Waits: []dispatch.WorkflowWait{{ID: id, TaskWait: &held}}}
	d.ended = append(d.ended, end.EndReason)
	return held, nil
}

type outsideWaitRig struct {
	t      *testing.T
	st     *store.Store
	rig    *issueRig
	w      *workflowRuntime
	runner *outbox
	board  *outsideWaitDispatch
	now    time.Time
	sent   []notify.Message
}

// newOutsideWaitRig is such a task whose first agent registered and died. declared says whether it had declared a wait.
func newOutsideWaitRig(t *testing.T, declared bool, ownJob *bool) *outsideWaitRig {
	t.Helper()
	ctx := t.Context()
	st, take := newOutsideBeforeReservation(t)
	r := &outsideWaitRig{t: t, st: st, rig: newIssueRig(t), now: time.Now().UTC().Truncate(time.Microsecond)}
	r.rig.sup.store, r.rig.sup.deps.Store = st, st
	r.rig.sup.deps.TaskClaim, r.rig.sup.deps.TaskProcessHeld = st.HasTaskClaim, st.TaskProcessHeld
	r.rig.sup.deps.Runtime = &outsideScopeFixture{Runtime: r.rig.rt, prove: func(context.Context, runtime.Locator, uint64) error { return nil }}
	source := outsideBeforeReservationSnapshot(take, true)
	source.Repository = new("example/project")
	team := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true, Status: "in_progress", Labeled: true}
	grantTeamPlan(&team, take.TeamRun)
	r.board = &outsideWaitDispatch{source: source, team: team}
	clock := func() time.Time { return r.now }
	r.w = &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: r.board, dispatchProject: "LEGION", projectID: r.rig.project,
		records: record.NewStore(), outbox: &outbox{supervisor: r.rig.sup}, log: quietLogger(), now: clock}
	r.runner = &outbox{pool: st.Pool(), records: r.w.records, now: clock, project: r.rig.project, dispatchProject: "LEGION",
		dispatch: r.board, log: quietLogger(), supervisor: r.rig.sup, reportSender: func(_ context.Context, m notify.Message) error {
			r.sent = append(r.sent, m)
			return nil
		}}

	r.passes(1)
	first := r.latest()
	if first.Launch != 1 || first.ProcessLocator == nil || r.starts() != 1 {
		t.Fatalf("the task stands at %+v after %d starts, want launch 1 after one", first, r.starts())
	}
	m, unpin, found, err := r.rig.sup.MachineOf(ctx, first.Claim)
	if err != nil || !found {
		t.Fatalf("read the agent's claim: found %t, %v", found, err)
	}
	t.Cleanup(unpin)
	const session = "outside-worker"
	r.rig.conns.Register(first.Claim, fake.NewConn())
	for _, ev := range []supervise.Event{
		supervise.RequestRegister{Claim: first.Claim, Generation: first.ProcessGeneration, Session: session,
			SessionFile: "/sessions/" + session + ".jsonl", PluginContract: api.DaemonAPIVersion()},
		supervise.RequestReady{Claim: first.Claim, Generation: first.ProcessGeneration, Session: session},
	} {
		if err := m.Handle(ctx, ev); err != nil {
			t.Fatalf("register the agent: %v", err)
		}
	}
	if err := st.RecordTaskSession(ctx, first, session); err != nil {
		t.Fatal(err)
	}
	r.board.source.Attempts[0].Launches = []dispatch.WorkflowLaunch{{Number: 1, Session: session, BindingID: first.BindingID}}
	if declared {
		held := report.TaskWait{ID: deadWaitID, Task: first.Task, Attempt: first.Attempt, Launch: 1, Session: session,
			WaitingOn: "the merge queue", WakeAt: r.now.Add(time.Hour), DeclaredAt: r.now, Current: true, OwnJob: ownJob}
		r.board.source.People = &dispatch.WorkflowPeople{Waits: []dispatch.WorkflowWait{{ID: deadWaitID, Current: true, TaskWait: &held}}}
	}
	r.rig.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
	if err := m.Handle(ctx, supervise.RuntimeObservation{Observation: runtime.Observation{
		Locator: *first.ProcessLocator, Kind: runtime.Gone, At: time.Now()}}); err != nil {
		t.Fatalf("observe the death of the agent: %v", err)
	}
	return r
}

func (r *outsideWaitRig) starts() int {
	return len(r.rig.rt.CallsOf("Spawn")) + len(r.rig.rt.CallsOf("Resume"))
}

func (r *outsideWaitRig) latest() store.SavedTaskLaunch {
	r.t.Helper()
	launch, found, err := r.st.LatestTaskLaunch(r.t.Context(), r.board.source.Issue, r.board.source.Tasks[0].Key, custodyTestAttempt)
	if err != nil || !found {
		r.t.Fatalf("read the newest launch: found %t, %v", found, err)
	}
	return launch
}

func (r *outsideWaitRig) passes(times int) {
	r.t.Helper()
	for range times {
		if err := r.w.applyTaskSnapshot(r.t.Context(), r.board.source, r.board, nil); err != nil {
			r.t.Fatalf("read the issue: %v", err)
		}
		if err := r.runner.RunOnce(r.t.Context()); err != nil {
			r.t.Fatalf("run the outbox: %v", err)
		}
		r.now = r.now.Add(5 * time.Minute)
	}
}

func (r *outsideWaitRig) want(when string, launch uint64, ended ...report.WaitEndReason) {
	r.t.Helper()
	if got := r.latest(); got.Launch != launch || r.starts() != int(launch) || !slices.Equal(r.board.ended, ended) || len(r.sent) != 0 {
		r.t.Errorf("%s the task is at launch %d after %d starts, with the ends %q of the wait and %d messages, want launch %d, the ends %q and no message",
			when, got.Launch, r.starts(), r.board.ended, len(r.sent), launch, ended)
	}
}

func TestAStandingWaitHoldsTheNextLaunchOfATaskOfAnotherIssue(t *testing.T) {
	t.Parallel()
	t.Run("without a wait the next launch starts at once (the control)", func(t *testing.T) {
		t.Parallel()
		r := newOutsideWaitRig(t, false, nil)
		r.passes(1)
		r.want("after one look", 2)
	})
	t.Run("the wait holds it until its time", func(t *testing.T) {
		t.Parallel()
		r := newOutsideWaitRig(t, true, nil)
		r.passes(3)
		r.want("while the wait stands", 1)
		r.now = r.now.Add(time.Hour)
		r.passes(3)
		r.want("after the time of the wait", 2, report.WaitEndDeadline)
	})
	t.Run("a wait that Dispatch ended starts the same attempt again, once", func(t *testing.T) {
		t.Parallel()
		r := newOutsideWaitRig(t, true, nil)
		r.passes(1)
		r.want("while the wait stands", 1)
		held := *r.board.source.People.Waits[0].TaskWait
		held.EndedAt, held.Current = &r.now, false
		r.board.source.People = &dispatch.WorkflowPeople{Waits: []dispatch.WorkflowWait{{ID: deadWaitID, TaskWait: &held}}}
		r.passes(3)
		r.want("after the wait ended", 2)
	})
	t.Run("a wait for the agent's own job holds nothing after its end", func(t *testing.T) {
		t.Parallel()
		r := newOutsideWaitRig(t, true, new(true))
		r.passes(1)
		r.want("after one look", 2, report.WaitEndAgentEnded)
	})
}
