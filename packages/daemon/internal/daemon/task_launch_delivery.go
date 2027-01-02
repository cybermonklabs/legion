package daemon

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/taskgraph"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/taskway"
)

func (w *workflowRuntime) settleTaskDeliveries(ctx context.Context, snapshot dispatch.WorkflowSnapshot) error {
	w.endSessionlessTaskLaunches(ctx, snapshot)
	launches, err := w.bootStore.ActiveTaskLaunches(ctx, snapshot.Issue)
	if err != nil {
		return err
	}
	for i, launch := range launches {
		if launches[i], err = w.saveReportedSession(ctx, snapshot, launch); err != nil {
			return err
		}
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
	retired := w.retireUnrecordedEndsOfDroppedTasks(ctx, snapshot)
	if retired != nil {
		return retired
	}
	replaced := func(a dispatch.WorkflowAttempt) bool { return !a.Current && a.Report == nil }
	var tasks []string
	for _, slot := range snapshot.Tasks {
		if slot.Cancelled {
			tasks = append(tasks, slot.Key)
		}
	}
	for _, a := range snapshot.Attempts {
		if replaced(a) {
			tasks = append(tasks, a.TaskKey)
		}
	}
	if len(tasks) == 0 {
		return retired
	}
	return errors.Join(retired, w.dropTurnsOf(ctx, snapshot, tasks, func(launch store.SavedTaskLaunch) bool {
		a, found := taskAttemptOf(snapshot, launch.Attempt)
		return taskLeftPlan(snapshot, launch) || found && replaced(a)
	}))
}

func (w *workflowRuntime) retireUnrecordedEndsOfDroppedTasks(ctx context.Context, snapshot dispatch.WorkflowSnapshot) error {
	for _, slot := range snapshot.Tasks {
		if !slot.Cancelled || slot.Attempt == "" {
			continue
		}
		a, found := taskAttemptOf(snapshot, slot.Attempt)
		if !found || !slices.ContainsFunc(a.Launches, func(held dispatch.WorkflowLaunch) bool {
			return held.Session == "" && !held.Retired && held.EndedAt == nil && held.ScopeEndedAt == nil
		}) {
			continue
		}
		launches, err := w.bootStore.TaskLaunches(ctx, snapshot.Issue, slot.Key)
		if err != nil {
			return err
		}
		for _, launch := range launches {
			if launch.Attempt != slot.Attempt || launch.TeamRun != slot.TeamRun || isOutsideTaskLaunch(launch) ||
				launch.EndedAt == nil || launch.Session != "" || launch.ExecutionEndedAt != nil || launch.ScopeEnd != nil ||
				a.Report != nil && a.Report.Launch == launch.Launch {
				continue
			}
			held, open, err := w.openDispatchTaskLaunch(ctx, launch)
			if err != nil {
				return err
			}
			if !open || held.Session != "" {
				continue
			}
			if _, err := w.retireTaskLaunchInDispatch(ctx, launch); err != nil {
				return err
			}
		}
	}
	return nil
}

func (w *workflowRuntime) dropTurnsOf(ctx context.Context, snapshot dispatch.WorkflowSnapshot, tasks []string, left func(store.SavedTaskLaunch) bool) error {
	launches, err := w.bootStore.OwedTurnLaunches(ctx, snapshot.Issue, tasks)
	if err != nil {
		return err
	}
	for _, launch := range launches {
		if !left(launch) {
			continue
		}
		held, err := w.bootStore.TaskClaimLaunches(ctx, launch.Claim)
		if err != nil {
			return err
		}
		if slices.ContainsFunc(held, func(other store.SavedTaskLaunch) bool {
			if other.Issue != snapshot.Issue {
				return other.EndedAt == nil && !other.Settled
			}
			a, found := taskAttemptOf(snapshot, other.Attempt)
			return other.EndedAt == nil && !left(other) && found && a.Current && !taskReportReceipted(a, other)
		}) {
			continue
		}
		m, unpin, exists, err := w.outbox.supervisor.MachineOf(ctx, launch.Claim)
		if err != nil {
			return err
		}
		if exists {
			err = m.DropEndedTurn(ctx, launch.ProcessGeneration)
			unpin()
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (w *workflowRuntime) endSessionlessTaskLaunches(ctx context.Context, snapshot dispatch.WorkflowSnapshot) {
	if w.outbox == nil {
		return
	}
	launches, err := w.bootStore.EndedSessionlessTaskLaunches(ctx, snapshot.Issue)
	if err != nil {
		w.logSessionlessEnd("read the ended task launches without a session", "issue", snapshot.Issue, "err", err)
		return
	}
	for _, launch := range launches {
		if err := w.endSessionlessTaskLaunch(ctx, snapshot, launch); err != nil {
			w.logSessionlessEnd("the end of a task launch without a session did not reach Dispatch", "issue", launch.Issue,
				"task", launch.Task, "attempt", launch.Attempt, "launch", launch.Launch, "err", err)
		}
	}
}

func (w *workflowRuntime) endSessionlessTaskLaunch(ctx context.Context, snapshot dispatch.WorkflowSnapshot, launch store.SavedTaskLaunch) error {
	a, found := taskAttemptOf(snapshot, launch.Attempt)
	if !found {
		return nil
	}
	i := slices.IndexFunc(a.Launches, func(held dispatch.WorkflowLaunch) bool { return held.Number == launch.Launch })
	if i < 0 || a.Launches[i].BindingID != "" && a.Launches[i].BindingID != launch.BindingID {
		return nil
	}
	byCommand, err := w.ranByCommand(ctx, launch)
	if err != nil {
		return err
	}
	if why := w.awaitsReport(launch, byCommand); why != "" {
		return nil
	}
	if err := w.bootStore.RecordSessionlessTaskExecutionEnd(ctx, launch); err != nil {
		return err
	}
	w.formerWaits.Delete(reportWait{launch.TaskLaunch})
	w.wakeOutbox(launch.Issue, record.OutboxKindTaskLaunchExecution)
	return nil
}

func (w *workflowRuntime) logSessionlessEnd(msg string, args ...any) {
	if w.log != nil {
		w.log.Warn(msg, args...)
	}
}

// saveReportedSession saves the session, and where it is missing the process, of a launch that Dispatch confirmed
// and has the report of. A daemon that ended after the confirmation saved neither, and no start comes back to a
// task that has its report.
func (w *workflowRuntime) saveReportedSession(ctx context.Context, snapshot dispatch.WorkflowSnapshot, launch store.SavedTaskLaunch) (store.SavedTaskLaunch, error) {
	a, _ := taskAttemptOf(snapshot, launch.Attempt)
	if launch.Session != "" || a.Report == nil || isOutsideTaskLaunch(launch) && outsideTaskNeverStarted(launch) {
		return launch, nil
	}
	for _, bound := range a.Launches {
		if bound.Session == "" || bound.BindingID != launch.BindingID || !a.Report.ForLaunch(launch.Issue, launch.Attempt, launch.Launch, bound.Session) {
			continue
		}
		if err := w.bootStore.RecordTaskSession(ctx, launch, bound.Session); err != nil {
			return launch, err
		}
		return w.bootStore.FollowTaskSession(ctx, launch)
	}
	return launch, nil
}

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

func (w *workflowRuntime) endMergersOfDroppedTasks(ctx context.Context, snapshot dispatch.WorkflowSnapshot) error {
	if !snapshot.Open {
		return nil
	}
	var failures []error
	for _, slot := range snapshot.Tasks {
		if slot.LaunchReady || !mergerOwesReport(snapshot, slot) || !slices.ContainsFunc(snapshot.Tasks, func(served dispatch.WorkflowTaskSlot) bool {
			return served.Key == *slot.Serves && served.Cancelled
		}) {
			continue
		}
		failures = append(failures, w.endMergerWithoutProcess(ctx, snapshot, slot))
	}
	return errors.Join(failures...)
}

func (w *workflowRuntime) endMergerWithoutProcess(ctx context.Context, snapshot dispatch.WorkflowSnapshot, slot dispatch.WorkflowTaskSlot) error {
	launch, found, err := w.bootStore.LatestTaskLaunch(ctx, snapshot.Issue, slot.Key, slot.Attempt)
	if err != nil || !found {
		return err
	}
	if ended, err := store.TaskProcessEnded(ctx, w.pool, launch); err != nil || !ended {
		return err
	}
	team, _ := launch.Claim.Issue()
	if allowed, err := w.taskLaunchAllowed(ctx, team); err != nil || !allowed {
		return err
	}
	byCommand, err := w.ranByCommand(ctx, launch)
	if err != nil {
		return err
	}
	if why := w.awaitsReport(launch, byCommand); why != "" {
		w.log.Info("the ended merger of a dropped task stays open in Dispatch", "issue", launch.Issue, "task", launch.Task,
			"attempt", launch.Attempt, "launch", launch.Launch, "reason", why)
		s := &taskStart{w: w, snapshot: snapshot, launch: launch, byCommand: byCommand}
		return s.wait(ctx, taskgraph.StartStep{Do: taskgraph.StartWaits, Missing: taskgraph.MissingReports})
	}
	if err := w.endReleasedTaskLaunch(ctx, launch); err != nil {
		return err
	}
	if _, err := w.endTaskLaunch(ctx, launch); err != nil {
		return err
	}
	w.formerWaits.Delete(reportWait{launch.TaskLaunch})
	w.log.Info("the ended merger of a dropped task is retired in Dispatch", "issue", launch.Issue, "task", launch.Task,
		"attempt", launch.Attempt, "launch", launch.Launch)
	w.readTaskIssueAgain(snapshot.Issue)
	return nil
}

// taskEnds keeps what the task reconcile last read about the open task launches of each issue: the
// process and session each one is bound to, and whether its task has ended. A task ends when Dispatch
// took the launch's report, when another attempt replaced the launch's attempt, or when the task left
// the plan. The record lives in this daemon's memory: until the reconcile reads an issue after the
// daemon starts, nothing is known to have ended there (unfinishedTask).
type taskEnds struct {
	mu     sync.Mutex
	issues map[string][]taskEnd
	unread map[string][]taskEnd
}

// taskEnd is one open task launch as the task reconcile last read it.
type taskEnd struct {
	launch     claim.TaskLaunch
	claim      claim.Token
	generation uint64
	session    string
	ended      bool
	waiting    bool
	ownJob     bool
}

func taskEndOfLaunch(launch store.SavedTaskLaunch) taskEnd {
	return taskEnd{launch: launch.TaskLaunch, claim: launch.Claim, generation: launch.ProcessGeneration, session: launch.Session}
}

func (e *taskEnds) restore(ctx context.Context, st *store.Store, runs map[claim.Token]taskway.Run) error {
	if e == nil {
		return nil
	}
	unread := map[string][]taskEnd{}
	for token, run := range runs {
		launches, err := st.TaskProcessLaunches(ctx, token, run.Generation)
		if err != nil {
			return fmt.Errorf("read the task launches of the recorded agent run of %s: %w", token, err)
		}
		for _, launch := range launches {
			if launch.EndedAt == nil && !launch.Settled {
				unread[launch.Issue] = append(unread[launch.Issue], taskEndOfLaunch(launch))
			}
		}
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.unread = unread
	return nil
}

func (e *taskEnds) read(snapshot dispatch.WorkflowSnapshot, launches []store.SavedTaskLaunch) {
	if e == nil {
		return
	}
	read := make([]taskEnd, 0, len(launches))
	for _, launch := range launches {
		end := taskEndOfLaunch(launch)
		end.ended = taskLeftPlan(snapshot, launch)
		if a, found := taskAttemptOf(snapshot, launch.Attempt); found && !end.ended {
			end.ended = !a.Current || taskReportReceipted(a, launch)
		}
		for _, wait := range snapshot.TaskWaits() {
			if wait.Current && wait.Attempt == launch.Attempt && wait.Launch == launch.Launch && wait.Session == launch.Session {
				end.waiting, end.ownJob = true, wait.OwnJob != nil && *wait.OwnJob
			}
		}
		read = append(read, end)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.issues == nil {
		e.issues = map[string][]taskEnd{}
	}
	e.issues[snapshot.Issue] = read
	delete(e.unread, snapshot.Issue)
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

func (e *taskEnds) waitsForOthers(issue string) bool {
	if e == nil {
		return false
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, read := range e.issues {
		if slices.ContainsFunc(read, func(end taskEnd) bool {
			of, _ := end.claim.Issue()
			return of == issue && end.waiting && !end.ownJob && !end.ended
		}) {
			return true
		}
	}
	return false
}

func (e *taskEnds) boundOpen(c supervise.Claim) bool {
	return e.boundWhere(c, func(taskEnd) bool { return true })
}

func (e *taskEnds) boundWaiting(c supervise.Claim) bool {
	return e.boundWhere(c, func(end taskEnd) bool { return end.waiting })
}

func (e *taskEnds) boundWhere(c supervise.Claim, counts func(taskEnd) bool) bool {
	if e == nil || c.Session == "" {
		return false
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if _, read := e.issues[c.Issue]; !read {
		return true
	}
	bound := func(end taskEnd) bool {
		return end.claim == c.Token && end.generation == c.Generation && end.session == c.Session
	}
	for _, unread := range e.unread {
		if slices.ContainsFunc(unread, bound) {
			return true
		}
	}
	for _, read := range e.issues {
		if slices.ContainsFunc(read, func(end taskEnd) bool { return bound(end) && !end.ended && counts(end) }) {
			return true
		}
	}
	return false
}
