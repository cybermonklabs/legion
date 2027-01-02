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
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/taskway"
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

// taskStartPass is a roster pass over one issue (applyTaskSnapshot) as it answers the starts the claims' machines
// asked the roster for (taskStartDue): the asks it took when it began, each claim whose task process the pass asked
// its machine to start (noteTaskProcessStart), and each claim whose start main's launch gate refused
// (refuseTaskProcessStart). A pass that never reached its task graph decision answers nothing, and keepUnanswered
// keeps its asks for the next.
type taskStartPass struct {
	issue    string
	asked    []claim.Token
	answered bool
	mu       sync.Mutex
	started  map[claim.Token]bool
	refused  map[claim.Token]bool
}

type taskStartPassKey struct{}

// withTaskStartPass carries pass in ctx, so that each task process start the pass makes is noted in it
// (noteTaskProcessStart).
func withTaskStartPass(ctx context.Context, pass *taskStartPass) context.Context {
	return context.WithValue(ctx, taskStartPassKey{}, pass)
}

// noteTaskProcessStart notes that the roster pass ctx carries (withTaskStartPass) asks the machine of claim token to
// start its task process (taskStart.startForMessage, taskStart.start). It notes the start whether or not the machine
// then starts the process. Outside a pass it notes nothing.
func noteTaskProcessStart(ctx context.Context, token claim.Token) {
	pass, ok := ctx.Value(taskStartPassKey{}).(*taskStartPass)
	if !ok || pass == nil {
		return
	}
	pass.mu.Lock()
	defer pass.mu.Unlock()
	if pass.started == nil {
		pass.started = make(map[claim.Token]bool)
	}
	pass.started[token] = true
}

func (pass *taskStartPass) startedClaim(token claim.Token) bool {
	pass.mu.Lock()
	defer pass.mu.Unlock()
	return pass.started[token]
}

// refuseTaskProcessStart notes that the roster pass ctx carries holds back the start of claim token's task process:
// main's launch gate (mayLaunch) refused it, or a replacement waits until the worker is free (taskStart.stillFree).
// The pass keeps that claim's ask unanswered for a later pass (answerTaskStarts), as a pass over a held issue keeps its
// asks: the pass started nothing, and the claim's machine must not start the process past the gate or the hold.
// Outside a pass it notes nothing.
func refuseTaskProcessStart(ctx context.Context, token claim.Token) {
	pass, ok := ctx.Value(taskStartPassKey{}).(*taskStartPass)
	if !ok || pass == nil {
		return
	}
	pass.mu.Lock()
	defer pass.mu.Unlock()
	if pass.refused == nil {
		pass.refused = make(map[claim.Token]bool)
	}
	pass.refused[token] = true
}

// heldBack reports whether the pass keeps the ask of claim token unanswered: main's launch gate refused its start, or
// its replacement waits until the worker is free, and the pass asked for no start of it.
func (pass *taskStartPass) heldBack(token claim.Token) bool {
	pass.mu.Lock()
	defer pass.mu.Unlock()
	return pass.refused[token] && !pass.started[token]
}

// takeTaskStartAsks begins the answers of a roster pass over issue: it takes the starts asked for since the last
// pass over the issue took them.
func (w *workflowRuntime) takeTaskStartAsks(issue string) *taskStartPass {
	return &taskStartPass{issue: issue, asked: w.taskStartAsks.take(issue)}
}

// keepUnanswered keeps the asks of a pass that answered none of them for the next pass over the issue.
func (w *workflowRuntime) keepUnanswered(pass *taskStartPass) {
	if !pass.answered {
		w.taskStartAsks.keep(pass.issue, pass.asked...)
	}
}

// taskStartAsks holds, for each issue, the claims whose machine asked the task roster for a start (taskStartDue)
// since the roster's last pass over the issue took them (takeTaskStartAsks). Its zero value holds none.
type taskStartAsks struct {
	mu     sync.Mutex
	issues map[string]map[claim.Token]struct{}
}

func (a *taskStartAsks) keep(issue string, tokens ...claim.Token) {
	if len(tokens) == 0 {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.issues == nil {
		a.issues = make(map[string]map[claim.Token]struct{})
	}
	asked := a.issues[issue]
	if asked == nil {
		asked = make(map[claim.Token]struct{})
		a.issues[issue] = asked
	}
	for _, token := range tokens {
		asked[token] = struct{}{}
	}
}

func (a *taskStartAsks) take(issue string) []claim.Token {
	a.mu.Lock()
	defer a.mu.Unlock()
	asked := a.issues[issue]
	delete(a.issues, issue)
	tokens := make([]claim.Token, 0, len(asked))
	for token := range asked {
		tokens = append(tokens, token)
	}
	slices.Sort(tokens)
	return tokens
}

// answerTaskStarts tells the machine of each claim whose ask the pass took whether the pass asked that machine to
// start the claim's task process (noteTaskProcessStart): the answer is what the pass did for the claim, not what its
// slots say. The machine makes a start the pass did not (supervise.Machine.AnswerTaskStart), such as the start of a
// reported worker that a start row wakes for a message to its role. A machine that still owes the start after its
// answer (a start the pass asked for that has not launched yet, or a launch that failed with no retry of its own)
// keeps asking, and the pass keeps its ask for the next pass over the issue. A done issue's pass launches no slot but
// its retro's, and a stopped, parked or unadmitted issue's none (taskgraph.Decide); a pass over an issue of another
// project launches none of it. A pass over an issue whose work is held keeps the asks for a later pass, as does one
// that cannot answer an ask, and it keeps unanswered the ask of a claim whose start main's launch gate refused in the
// pass (refuseTaskProcessStart), also when the hold ended after the gate.
func (w *workflowRuntime) answerTaskStarts(ctx context.Context, pass *taskStartPass) error {
	pass.answered = true
	if len(pass.asked) == 0 {
		return nil
	}
	if w.beforeTaskStartAnswers != nil {
		// A test's hook, nil in production: it runs after the pass's starts and before the pass reads the issue's hold.
		w.beforeTaskStartAnswers(ctx, pass.issue)
	}
	if hold, err := w.taskWorkHold(ctx, pass.issue); hold != taskWorkFree || err != nil {
		w.taskStartAsks.keep(pass.issue, pass.asked...)
		return err
	}
	var failures []error
	for _, token := range pass.asked {
		if pass.heldBack(token) {
			w.taskStartAsks.keep(pass.issue, token)
			continue
		}
		asking, err := w.answerTaskStart(ctx, token, pass.startedClaim(token))
		if asking || err != nil {
			w.taskStartAsks.keep(pass.issue, token)
		}
		if err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

// answerTaskStart answers the ask of the machine of claim token, if the daemon holds that machine. An ask lives in
// its machine's memory, so a machine the daemon does not hold has none.
func (w *workflowRuntime) answerTaskStart(ctx context.Context, token claim.Token, started bool) (bool, error) {
	m, held := w.outbox.supervisor.Machine(token)
	if !held {
		return false, nil
	}
	return m.AnswerTaskStart(ctx, started)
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
