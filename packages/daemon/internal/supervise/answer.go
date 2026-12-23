package supervise

import "context"

type Answer struct {
	Model string
}

type sessionAnswer struct {
	Answer
	session string
}

func answered(m *Machine, _ context.Context, ev Event) error {
	a := ev.(StreamAnswered)
	m.answer.Store(&sessionAnswer{Answer: Answer{Model: a.Model}, session: m.claim.Session})
	m.runStopReason = a.StopReason
	m.answeredSinceTake = true
	m.cardsAnswered()
	return nil
}

const (
	stopReasonError   = "error"
	stopReasonAborted = "aborted"
)

func (m *Machine) LastAnswer() Answer {
	last := m.answer.Load()
	if last == nil || last.session != m.view.Load().Session {
		return Answer{}
	}
	return last.Answer
}

func (m *Machine) retiredAnswer() string {
	if m.claim.State != StateRetired {
		return ""
	}
	if last := m.answer.Load(); last != nil && last.session == m.claim.Session {
		return last.Model
	}
	return ""
}
