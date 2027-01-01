package daemon

import (
	"context"
	"slices"
	"sync"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func (w *workflowRuntime) settleTaskDeliveries(ctx context.Context, snapshot dispatch.WorkflowSnapshot) error {
	launches, err := w.bootStore.ActiveTaskLaunches(ctx, snapshot.Issue)
	if err != nil {
		return err
	}
	w.taskEnds.read(snapshot, launches)
	for _, launch := range launches {
		if err := w.markSettledTask(ctx, snapshot, launch); err != nil {
			return err
		}
		if err := w.settleTaskDelivery(ctx, snapshot, launch); err != nil {
			return err
		}
	}
	return nil
}

// markSettledTask stores whether the agent of a launch is done with its task, for the readers of the record that must not
// disturb one that is (record.LiveTaskWorkers). A report that Dispatch accepted settles its task: Dispatch returns no
// report of a task.
func (w *workflowRuntime) markSettledTask(ctx context.Context, snapshot dispatch.WorkflowSnapshot, launch store.SavedTaskLaunch) error {
	a, found := taskAttemptOf(snapshot, launch.Attempt)
	if !found {
		return nil
	}
	settled := !a.Current || taskReportReceipted(a, launch)
	if settled == launch.Settled {
		return nil
	}
	return w.bootStore.MarkTaskLaunchSettled(ctx, launch, settled)
}

func (w *workflowRuntime) settleTaskDelivery(ctx context.Context, snapshot dispatch.WorkflowSnapshot, launch store.SavedTaskLaunch) error {
	a, found := taskAttemptOf(snapshot, launch.Attempt)
	if !found {
		return nil
	}
	if taskLeftPlan(snapshot, launch) {
		return w.endReleasedTaskLaunch(ctx, launch)
	}
	over := !a.Current || taskReportReceipted(a, launch)
	w.custodyRefusals.settle(launch.TaskLaunch, over, slices.ContainsFunc(snapshot.Tasks, func(slot dispatch.WorkflowTaskSlot) bool {
		return slot.Attempt == launch.Attempt && !slot.LaunchReady
	}))
	if !over {
		return nil
	}
	if !a.Current && slices.ContainsFunc(a.Launches, func(held dispatch.WorkflowLaunch) bool {
		return held.Number == launch.Launch && held.EndResult == report.RepositoryCorrected
	}) {
		busy, shared, err := w.formerTaskAgentUse(ctx, snapshot, launch)
		if err != nil {
			return err
		}
		if !busy && !shared {
			return w.endReleasedTaskLaunch(ctx, launch)
		}
	}
	m, unpin, exists, err := w.outbox.supervisor.MachineOf(ctx, launch.Claim)
	if err != nil || !exists {
		return err
	}
	defer unpin()
	c := m.View().Claim
	p := c.Pending
	// A report can reach Dispatch before the turn's result reaches this daemon; the drop waits for that
	// result, which marks the delivery ran (supervise.Machine.DropSettledTaskDelivery).
	if p != nil && p.TaskLaunch != nil && *p.TaskLaunch == launch.TaskLaunch &&
		(c.State != supervise.StateWorking || p.ConfirmedAt.IsZero()) {
		return m.DropSettledTaskDelivery(ctx, launch.TaskLaunch)
	}
	return nil
}

func taskReportReceipted(attempt dispatch.WorkflowAttempt, launch store.SavedTaskLaunch) bool {
	r := attempt.Report
	return r != nil && r.Status != report.Returned && r.ForLaunch(launch.Issue, launch.Attempt, launch.Launch, launch.Session)
}

// taskLeftPlan says that the plan cancelled the task of the launch's team run.
func taskLeftPlan(snapshot dispatch.WorkflowSnapshot, launch store.SavedTaskLaunch) bool {
	return slices.ContainsFunc(snapshot.Tasks, func(slot dispatch.WorkflowTaskSlot) bool {
		return slot.Key == launch.Task && slot.Cancelled && slot.TeamRun == launch.TeamRun
	})
}

// taskEnds keeps what the task reconcile last read about the open task launches of each issue: the
// process and session each one is bound to, and whether its task has ended. A task ends when Dispatch
// took the launch's report, when another attempt replaced the launch's attempt, or when the task left
// the plan. The record lives in this daemon's memory: until the reconcile reads an issue after the
// daemon starts, nothing is known to have ended there (unfinishedTask).
type taskEnds struct {
	mu     sync.Mutex
	issues map[string][]taskEnd
}

// taskEnd is one open task launch as the task reconcile last read it.
type taskEnd struct {
	launch     claim.TaskLaunch
	claim      claim.Token
	generation uint64
	session    string
	ended      bool
}

func (e *taskEnds) read(snapshot dispatch.WorkflowSnapshot, launches []store.SavedTaskLaunch) {
	if e == nil {
		return
	}
	read := make([]taskEnd, 0, len(launches))
	for _, launch := range launches {
		ended := taskLeftPlan(snapshot, launch)
		if a, found := taskAttemptOf(snapshot, launch.Attempt); found && !ended {
			ended = !a.Current || taskReportReceipted(a, launch)
		}
		read = append(read, taskEnd{launch: launch.TaskLaunch, claim: launch.Claim, generation: launch.ProcessGeneration,
			session: launch.Session, ended: ended})
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.issues == nil {
		e.issues = map[string][]taskEnd{}
	}
	e.issues[snapshot.Issue] = read
}

// ended says whether the task of the launch has ended as the reconcile last read it. A launch that the
// reconcile no longer reads as open has ended too: its process ended, or the launch ended unstarted.
// Before the reconcile reads the launch's issue, its task is not known to have ended.
func (e *taskEnds) ended(launch claim.TaskLaunch) bool {
	if e == nil {
		return false
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	read, held := e.issues[launch.Issue]
	if !held {
		return false
	}
	at := slices.IndexFunc(read, func(end taskEnd) bool { return end.launch == launch })
	return at < 0 || read[at].ended
}

// boundOpen says whether a launch bound to the session and process generation of the claim has a task
// that has not ended. Before the reconcile reads the claim's issue, it says so as well, since the
// claim may hold one. A daemon that reconciles no task holds no launch.
func (e *taskEnds) boundOpen(c supervise.Claim) bool {
	if e == nil || c.Session == "" {
		return false
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if _, read := e.issues[c.Issue]; !read {
		return true
	}
	for _, read := range e.issues {
		if slices.ContainsFunc(read, func(end taskEnd) bool {
			return end.claim == c.Token && end.generation == c.Generation && end.session == c.Session && !end.ended
		}) {
			return true
		}
	}
	return false
}
