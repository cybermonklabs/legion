package supervise

import (
	"bytes"
	"context"
	"errors"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// ControllerStartMessage is the task that a controller the daemon started gets first.
const ControllerStartMessage = "Legion controller start: read your open records and the live state, as step 1 of your role's Workflow says. Then end the turn."

// TaskKind says how a delivery ends. A TaskOfPhase ends with the agent's completion, a
// retrospective's and a production look's among them; each other kind ends with its turn.
type TaskKind string

const (
	TaskOfPhase           TaskKind = "phase"
	TaskOfOperator        TaskKind = "operator"
	TaskOfRestart         TaskKind = "restart"
	TaskOfNews            TaskKind = "news"
	TaskOfControllerStart TaskKind = "controller-start"
)

func (d Delivery) Kind() TaskKind {
	switch {
	case d.Relaunch():
		return TaskOfRestart
	case d.NewsOnly || d.WaitID != "":
		return TaskOfNews
	case d.reportsBack():
		return TaskOfPhase
	case d.Task == ControllerStartMessage:
		return TaskOfControllerStart
	}
	return TaskOfOperator
}

var ErrTaskNotCurrent = errors.New("the task is not the claim's current task")

// TaskStarted records that the claim's agent has the task of delivery id. The plugin's report and
// the worker stream race, so a report that comes before the turn's start waits for that start, as
// AskCarried's does. A repeat changes nothing.
func (m *Machine) TaskStarted(ctx context.Context, asker Claim, id string) error {
	m.mu.Lock()
	defer m.unlock()
	m.section = "TaskStarted"
	if err := m.rereadWait(); err != nil {
		return err
	}
	if askerMoved(m.claim, asker) {
		return ErrTaskNotCurrent
	}
	if d := m.claim.unreported(); d != nil && d.ID == id {
		return nil
	}
	p := m.claim.Pending
	if id == "" || p == nil || p.ID != id {
		return ErrTaskNotCurrent
	}
	if !p.ConfirmedAt.IsZero() {
		return nil
	}
	_, _, told := p.message(m.claim, m.deps.CommentReviews)
	m.carried.abandoned = m.carried.abandoned || told.abandoned
	m.carried.ended = m.carried.ended || told.ended
	m.asked = askedTask{delivery: id, news: bytes.Clone(p.News), carried: true}
	m.log.Info("supervise: the claim's own plugin says its agent has the task", "delivery", id, "kind", string(p.Kind()),
		"issue", m.claim.Issue, "state", string(m.claim.State), "controller", claim.IsController(m.claim.Role, m.claim.Issue, m.claim.Tree))
	if m.claim.State != StateWorking {
		return nil
	}
	m.turnsDelivery = id
	return m.durableWrite(ctx, StateWorking, m.confirmAsked)
}
