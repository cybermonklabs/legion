package supervise

import "context"

type Answer struct {
	Model string
}

type sessionAnswer struct {
	Answer
	session string
}

// this one is of a launch of that session, the one that spawned it or a resume of it. It keeps
// the last answer's stop reason and that a model answered since the task's take, so the turn's
// end can decide whether the task was worked (classifyTaskTurnEnd).
func answered(m *Machine, _ context.Context, ev Event) error {
	a := ev.(StreamAnswered)
	m.answer.Store(&sessionAnswer{Answer: Answer{Model: a.Model}, session: m.claim.Session})
	m.runStopReason = a.StopReason
	m.answeredSinceTake = true
	m.cardsAnswered()
	return nil
}

// stopReasonError is the stop reason of an assistant message whose provider request failed, and
// stopReasonAborted that of one an abort ended, a person's stop among them (Oh My Pi's
// AssistantMessage.stopReason).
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
