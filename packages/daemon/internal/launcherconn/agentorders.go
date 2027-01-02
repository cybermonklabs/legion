package launcherconn

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// AgentCancelTurn orders the launcher of that run to end this turn, and returns false when this turn does
// not run.
func (a Agents) AgentCancelTurn(ctx context.Context, token claim.Token, podUID string, generation uint64, turn string) (bool, error) {
	session, conversation, err := a.launchers.orderSession(token, podUID, generation, shimwire.LauncherOrderCancelTurn)
	if err != nil {
		return false, err
	}
	frame := shimwire.LauncherCancelTurn{ID: rand.Text(), Generation: generation, Session: conversation, Turn: turn}
	answer, err := giveOrder[shimwire.LauncherCancelTurnAnswer](ctx, a.launchers, session, frame, frame.ID, cancelBound)
	switch {
	case err != nil:
		return false, err
	case answer.Error != nil:
		return false, answer.Error
	}
	return *answer.Cancelled, nil
}

// AgentCompact orders the launcher of that run to compact the agent's conversation. When it compacted
// nothing, the reason says why.
func (a Agents) AgentCompact(ctx context.Context, token claim.Token, podUID string, generation uint64, instructions string) (compacted bool, reason string, err error) {
	session, conversation, err := a.launchers.orderSession(token, podUID, generation, shimwire.LauncherOrderCompact)
	if err != nil {
		return false, "", err
	}
	frame := shimwire.LauncherCompact{ID: rand.Text(), Generation: generation, Session: conversation, Instructions: instructions}
	answer, err := giveOrder[shimwire.LauncherCompactAnswer](ctx, a.launchers, session, frame, frame.ID, runtime.CompactTimeout)
	switch {
	case err != nil:
		return false, "", err
	case answer.Error != nil:
		return false, "", answer.Error
	}
	return *answer.Compacted, answer.Reason, nil
}

// AgentTaskWaits tells the launcher of that run that Envoy took the notice of launch for the agent's session. It
// returns runtime.ErrAgentNotOpen when that run has no session open, and runtime.ErrOrderStale when it has another
// session open.
func (a Agents) AgentTaskWaits(ctx context.Context, token claim.Token, podUID string, generation uint64, session string, launch shimwire.LauncherTaskLaunch) error {
	held, conversation, err := a.launchers.orderSession(token, podUID, generation, shimwire.LauncherOrderTaskWaits)
	if err != nil {
		return err
	}
	if conversation != session {
		return fmt.Errorf("%w: the run has session %s open, and the launch is bound to %s", runtime.ErrOrderStale, conversation, session)
	}
	frame := shimwire.LauncherTaskWaits{ID: rand.Text(), Generation: generation, Session: conversation, Launch: launch}
	answer, err := giveOrder[shimwire.LauncherTaskWaitsAnswer](ctx, a.launchers, held, frame, frame.ID, cancelBound)
	switch {
	case err != nil:
		return err
	case answer.Error != nil:
		return answer.Error
	}
	return nil
}

// AgentAdmission reads the turn admission of that run from its launcher, which says what the agent still has to
// do. It changes nothing.
func (a Agents) AgentAdmission(ctx context.Context, token claim.Token, podUID string, generation uint64) (shimwire.LauncherAdmissionStatus, error) {
	session, _, err := a.launchers.orderSession(token, podUID, generation, shimwire.LauncherOrderAdmission)
	if err != nil {
		return shimwire.LauncherAdmissionStatus{}, err
	}
	frame := shimwire.LauncherAdmission{ID: rand.Text(), Generation: generation, Op: shimwire.AdmissionOpStatus}
	answer, err := giveOrder[shimwire.LauncherAdmissionAnswer](ctx, a.launchers, session, frame, frame.ID, cancelBound)
	switch {
	case err != nil:
		return shimwire.LauncherAdmissionStatus{}, err
	case answer.Error != nil:
		return shimwire.LauncherAdmissionStatus{}, answer.Error
	case answer.Unsupported:
		return shimwire.LauncherAdmissionStatus{}, fmt.Errorf("the launcher has no agent run for generation %d", generation)
	}
	return *answer.Status, nil
}

func (d *Launchers) orderSession(token claim.Token, podUID string, generation uint64, order string) (*Session, string, error) {
	session := d.agentSession(token, podUID, generation)
	if session == nil {
		return nil, "", runtime.ErrAgentNotOpen
	}
	if !slices.Contains(session.orders, order) {
		return nil, "", fmt.Errorf("%w: %s", runtime.ErrOrderNotTaken, order)
	}
	conversation := session.agent().Session
	if conversation == "" {
		return nil, "", runtime.ErrAgentNotOpen
	}
	return session, conversation, nil
}

func (s *Session) agent() shimwire.LauncherAgent {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state.Child == nil || s.state.Child.Agent == nil {
		return shimwire.LauncherAgent{}
	}
	return *s.state.Child.Agent
}

func giveOrder[A interface{ Validate() error }](ctx context.Context, d *Launchers, session *Session,
	frame shimwire.Frame, id string, bound time.Duration,
) (A, error) {
	ctx, cancel := context.WithTimeout(ctx, bound)
	defer cancel()
	answer, _, err := d.RequestSession(ctx, session, frame, id)
	said, ok := answer.(A)
	switch {
	case err != nil:
	case !ok:
		err = fmt.Errorf("it sent %T", answer)
	default:
		err = said.Validate()
	}
	if err != nil {
		return said, errors.Join(runtime.ErrOrderUnanswered, err)
	}
	return said, nil
}
