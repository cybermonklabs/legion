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

// AgentAdmission gives the launcher of that run an admission order (close, open, release or status) and returns
// the status after it. A launcher without an agent run for the generation says so with ErrOrderNotTaken: the
// caller must not take that for an open gate with nothing in it.
func (a Agents) AgentAdmission(ctx context.Context, token claim.Token, podUID string, generation uint64, op shimwire.AdmissionOp) (shimwire.LauncherAdmissionStatus, error) {
	session, _, err := a.launchers.orderSession(token, podUID, generation, shimwire.LauncherOrderAdmission)
	if err != nil {
		return shimwire.LauncherAdmissionStatus{}, err
	}
	frame := shimwire.LauncherAdmission{ID: rand.Text(), Generation: generation, Op: op}
	answer, err := giveOrder[shimwire.LauncherAdmissionAnswer](ctx, a.launchers, session, frame, frame.ID, admissionBound)
	switch {
	case err != nil:
		return shimwire.LauncherAdmissionStatus{}, err
	case answer.Error != nil:
		return shimwire.LauncherAdmissionStatus{}, answer.Error
	case answer.Unsupported:
		return shimwire.LauncherAdmissionStatus{}, fmt.Errorf("%w: the launcher runs no agent run for generation %d", runtime.ErrOrderNotTaken, generation)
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
