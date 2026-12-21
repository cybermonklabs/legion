package supervise

import "context"

// Answer is the model that answered the claim's agent last, as `<provider>/<model>` (or the
// model alone when the agent's frame named no provider). The zero Answer is no answer: none since
// this machine was built (from a retired claim's row, the one its retirement kept:
// Claim.AnsweredModel), or none in the claim's current session; or one whose model no store can
// keep, which the stream reads as an answer that names no model (stream.Answered).
type Answer struct {
	Model string
}

// sessionAnswer is an answer with the session it was given in.
type sessionAnswer struct {
	Answer
	session string
}

// answered keeps the model that just answered, under the session the claim records now: the fence
// has dropped an answer of a launch before that session's spawn (Machine.fence, sessionFrom), so
// this one is of a launch of that session, the one that spawned it or a resume of it. It keeps too
// whether the answer stopped on the provider's failure, which the last answer of a run says of the
// run (Machine.runErrored), whether an abort ended it (Machine.runAborted), and that a model
// answered since the task's take (Machine.answeredSinceTake): they say at the turn's end whether
// the task was worked (turnEnded). It writes nothing to the store and leaves the claim exactly
// where it found it.
func answered(m *Machine, _ context.Context, ev Event) error {
	a := ev.(StreamAnswered)
	m.answer.Store(&sessionAnswer{Answer: Answer{Model: a.Model}, session: m.claim.Session})
	m.runErrored, m.runAborted = a.StopReason == stopReasonError, a.StopReason == stopReasonAborted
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

// LastAnswer is the model that answered last in the claim's session, as the machine last
// published that session (View): an answer given under another session, before a fresh session
// replaced it or before the session was abandoned, is none. So a reader that pairs the session of
// View with this model never names a model that did not serve that session. It never waits on
// the decision in flight, so a transaction may call it while the machine is deciding.
func (m *Machine) LastAnswer() Answer {
	last := m.answer.Load()
	if last == nil || last.session != m.view.Load().Session {
		return Answer{}
	}
	return last.Answer
}

// retiredAnswer is the model a claim write keeps (Claim.AnsweredModel): the last answer, where the
// machine writes the claim retired and that answer was given in the session the claim records, and
// none otherwise. A retired claim ignores every later answer (the table's ignore of onAnswered in
// processless states), so the kept model is the one LastAnswer gives for as long as the machine is
// held. A live claim's write keeps none: an answer writes nothing, so a model kept by an earlier
// write could name a model a later answer replaced.
func (m *Machine) retiredAnswer() string {
	if m.claim.State != StateRetired {
		return ""
	}
	if last := m.answer.Load(); last != nil && last.session == m.claim.Session {
		return last.Model
	}
	return ""
}
