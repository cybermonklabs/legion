package supervise

import (
	"context"
	"fmt"
)

type TaskHold string

const (
	TaskHeldByPause   TaskHold = "pause"
	TaskHeldByRelease TaskHold = "release"
)

// CurrentTask is what a claim's agent should be doing. Held and Delivery are never both set, and a
// zero value is no task. Text is the task as the daemon would send it now. More says that the agent
// has a second one, its unreported task, behind this message: it asks again when this turn ends.
type CurrentTask struct {
	Delivery Delivery
	Text     string
	More     bool
	Held     TaskHold
}

// Started holds after a process died in the turn that took the task, which clears ConfirmedAt and
// marks the delivery interrupted.
func (t CurrentTask) Started() bool {
	return !t.Delivery.ConfirmedAt.IsZero() || t.Delivery.Interrupted
}

// reportsBack says that a completion ends the task: a phase's, a retrospective's or a look's at
// production. Every other delivery ends with the turn that took it: an operator's task, news, the
// end of a declared wait and the sentence of a relaunch.
func (d Delivery) reportsBack() bool {
	return (d.Phase != "" || d.RetroRun != 0 || d.CheckLook.Look != 0) && !d.NewsOnly && d.WaitID == "" && !d.Relaunch()
}

func (r RequestDeliver) reportsBack() bool {
	return Delivery{ID: r.ID, Phase: r.Phase, RetroRun: r.RetroRun, CheckLook: r.CheckLook, NewsOnly: r.NewsOnly, WaitID: r.WaitID}.reportsBack()
}

// unreported is the task that Claim.Current keeps, unless the claim was given a newer entry since:
// a release before the column assigned that entry and left the column as it was.
func (c Claim) unreported() *Delivery {
	if d := c.Current; d != nil && d.Entry >= c.GivenEntryOf(d.Role) {
		return d
	}
	return nil
}

// OwesReportOn says whether the delivery id is the task that the claim's next completion ends. A
// newer task in the slot is that task from the moment it is queued, before the agent has read it.
func (c Claim) OwesReportOn(id string) bool {
	if p := c.Pending; p != nil && p.reportsBack() {
		return p.ID == id
	}
	d := c.unreported()
	return d != nil && d.ID == id
}

// currentDelivery is the delivery in the slot while the agent has not read it or owes a report on
// it. Otherwise it is the agent's unreported task, if there is one.
func (c Claim) currentDelivery() (d *Delivery, more bool) {
	p, unreported := c.Pending, c.unreported()
	switch {
	case p == nil:
		return unreported, false
	case unreported == nil || p.reportsBack():
		return p, false
	case p.ConfirmedAt.IsZero():
		return p, true
	}
	return unreported, false
}

// CurrentTask answers in any state of the claim, a running turn too, and changes nothing: it leaves
// no mark of the question and writes no row, so a plugin can ask as often as it likes.
func (m *Machine) CurrentTask(ctx context.Context, asker Claim) (CurrentTask, error) {
	m.mu.Lock()
	defer m.unlock()
	m.section = "CurrentTask"
	if err := m.rereadWait(); err != nil {
		return CurrentTask{}, err
	}
	if askerMoved(m.claim, asker) {
		return CurrentTask{}, nil
	}
	if _, paused := m.pauseHolds(); paused {
		return CurrentTask{Held: TaskHeldByPause}, nil
	}
	if m.deps.ProjectReleaseHolds != nil && m.deps.ProjectReleaseHolds() {
		return CurrentTask{Held: TaskHeldByRelease}, nil
	}
	held, more := m.claim.currentDelivery()
	if held == nil {
		return CurrentTask{}, nil
	}
	d := *held
	drop, err := m.pendingDrop(ctx, d)
	if err != nil {
		return CurrentTask{}, fmt.Errorf("read whether task %s of %s still stands: %w", d.ID, m.claim.Token, err)
	}
	if drop != keepsTask {
		return CurrentTask{}, nil
	}
	if m.deps.WorkingCopy != nil && (d.Phase != "" || d.RetroRun != 0) && !d.NewsOnly {
		if d.Task, d.News, err = m.deps.WorkingCopy(ctx, m.claim, d); err != nil {
			return CurrentTask{}, fmt.Errorf("read the working copy of task %s of %s: %w", d.ID, m.claim.Token, err)
		}
	}
	prefix, body, _ := d.message(m.claim, m.deps.CommentReviews)
	return CurrentTask{Delivery: d, Text: prefix + body, More: more}, nil
}
