package supervise

import (
	"context"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/envoy/steprecord"
)

type Answer struct {
	Model string
}

type sessionAnswer struct {
	Answer
	session string
}

type TaskModelAnswer struct {
	claim.TaskLaunch
	claim.TaskLaunchProof
	Session     string
	Generation  uint64
	Incarnation string
	Model       string
}

func answered(m *Machine, ctx context.Context, ev Event) error {
	a := ev.(StreamAnswered)
	m.answer.Store(&sessionAnswer{Answer: Answer{Model: a.Model}, session: m.claim.Session})
	c, p := m.claim, m.claim.Pending
	if c.State != StateWorking || c.Session == "" || c.Locator == nil || a.Generation != c.Generation ||
		!steprecord.AgentTextHolds(a.Model) || p == nil || p.TaskLaunch == nil || p.ConfirmedAt.IsZero() ||
		m.turnsDelivery != p.ID {
		return nil
	}
	conn, held := m.deps.Conns.Conn(c.Token)
	if !held || a.ConnSequence != conn.Sequence() {
		return nil
	}
	if m.claim.TaskModelAnswer != nil {
		if err := m.persist(ctx); err != nil {
			return err
		}
		m.claim.TaskModelAnswer = nil
	}
	if p.ObservedTaskModel {
		return nil
	}
	p.ObservedTaskModel = true
	m.claim.TaskModelAnswer = &TaskModelAnswer{
		TaskLaunch: *p.TaskLaunch, TaskLaunchProof: p.TaskLaunchProof, Session: c.Session,
		Generation: c.Generation, Incarnation: c.Locator.Incarnation, Model: a.Model,
	}
	if err := m.persist(ctx); err != nil {
		return err
	}
	m.claim.TaskModelAnswer = nil
	return nil
}

func (m *Machine) LastAnswer() Answer {
	last := m.answer.Load()
	if last == nil || last.session != m.view.Load().Session {
		return Answer{}
	}
	return last.Answer
}

func (m *Machine) endedAnswer() string {
	if m.claim.State != StateQueued || !m.claim.Launched() {
		return ""
	}
	if last := m.answer.Load(); last != nil && last.session == m.claim.Session {
		return last.Model
	}
	return ""
}
