package daemon

import (
	"cmp"
	"context"
	"errors"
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
	for _, launch := range launches {
		if err := w.settleTaskDelivery(ctx, snapshot, launch); err != nil {
			return err
		}
	}
	return nil
}

// taskStartPass is a roster pass over one issue (applyTaskSnapshot) as it answers the starts the claims' machines
// asked the roster for (taskStartDue): the asks it took when it began, and each slot its task graph decision
// launched. A pass that never reached that decision answers nothing, and keepUnanswered keeps its asks for the next.
type taskStartPass struct {
	issue    string
	asked    []claim.Token
	launched []dispatch.WorkflowTaskSlot
	answered bool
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

// answerTaskStarts tells the machine of each claim whose ask the pass took whether a slot the pass's task graph
// decision launched serves the claim (taskSlotServes). The pass started a claim that holds no task and that such a
// slot serves; the machine starts any other (supervise.Machine.AnswerTaskStart), such as a reported worker a start row
// asks to run a production check's look. A done issue's pass launches no slot but its retro's, and a stopped, parked
// or unadmitted issue's none (taskgraph.Decide); a pass over an issue of another project launches none of it. A pass
// over an issue whose work is held keeps the asks for a later pass, as does one that cannot read or answer an ask.
func (w *workflowRuntime) answerTaskStarts(ctx context.Context, snapshot dispatch.WorkflowSnapshot, pass *taskStartPass) error {
	pass.answered = true
	if len(pass.asked) == 0 {
		return nil
	}
	if hold, err := w.taskWorkHold(ctx, pass.issue); hold != taskWorkFree || err != nil {
		w.taskStartAsks.keep(pass.issue, pass.asked...)
		return err
	}
	var failures []error
	for _, token := range pass.asked {
		if err := w.answerTaskStart(ctx, snapshot, pass.launched, token); err != nil {
			w.taskStartAsks.keep(pass.issue, token)
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

func (w *workflowRuntime) answerTaskStart(ctx context.Context, snapshot dispatch.WorkflowSnapshot, launched []dispatch.WorkflowTaskSlot, token claim.Token) error {
	m, unpin, exists, err := w.outbox.supervisor.MachineOf(ctx, token)
	if err != nil || !exists {
		return err
	}
	defer unpin()
	served, err := w.taskSlotServes(ctx, snapshot, launched, m.View().Claim)
	if err != nil {
		return err
	}
	return m.AnswerTaskStart(ctx, served)
}

// taskSlotServes says whether a slot the roster's pass launched (taskStartPass.launched) serves claim c, so that the
// pass started c's process (launchSelectedTask). Such a slot is launch-ready with a current attempt of its task whose
// report Dispatch does not hold, and its latest launch is c's, or it has none and is of c's role, so the pass may
// give c its first launch of it; a ready slot of c's role with no attempt yet is taken first. An answer that a slot
// serves c when the pass then starts nothing leaves the start unmade; an answer that none does when the pass starts
// c leaves one start, since a task process start refuses a claim whose launch is under way.
func (w *workflowRuntime) taskSlotServes(ctx context.Context, snapshot dispatch.WorkflowSnapshot, launched []dispatch.WorkflowTaskSlot, c supervise.Claim) (bool, error) {
	for _, slot := range launched {
		if slot.Attempt == "" {
			if slot.Ready && taskRuntimeRole(slot.Role) == c.Role {
				return true, nil
			}
			continue
		}
		attempt, found := taskAttemptOf(snapshot, slot.Attempt)
		if !slot.LaunchReady || !found || attempt.TaskKey != slot.Key || attempt.Report != nil {
			continue
		}
		launch, found, err := w.bootStore.LatestTaskLaunch(ctx, snapshot.Issue, slot.Key, attempt.ID)
		if err != nil {
			return false, err
		}
		if found && launch.Claim == c.Token || !found && taskRuntimeRole(cmp.Or(attempt.Definition.Role, slot.Role)) == c.Role {
			return true, nil
		}
	}
	return false, nil
}

func (w *workflowRuntime) settleTaskDelivery(ctx context.Context, snapshot dispatch.WorkflowSnapshot, launch store.SavedTaskLaunch) error {
	a, found := taskAttemptOf(snapshot, launch.Attempt)
	if !found {
		return nil
	}
	if slices.ContainsFunc(snapshot.Tasks, func(slot dispatch.WorkflowTaskSlot) bool {
		return slot.Key == launch.Task && slot.Cancelled && slot.TeamRun == launch.TeamRun
	}) {
		return w.endReleasedTaskLaunch(ctx, launch)
	}
	over := !a.Current || taskReportReceipted(a, launch)
	w.custodyRefusals.settle(launch.TaskLaunch, over, slices.ContainsFunc(snapshot.Tasks, func(slot dispatch.WorkflowTaskSlot) bool {
		return slot.Attempt == launch.Attempt && !slot.LaunchReady
	}))
	if !over {
		return nil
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
