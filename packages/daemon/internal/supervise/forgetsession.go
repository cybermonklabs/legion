package supervise

import (
	"context"
	"errors"
	"fmt"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

const forgetRequest = "forget-session"

// ErrForgetUnconfirmed is the answer of a ForgetSession one of whose tries to write the claim may have landed, with
// none confirmed. The machine keeps the session forgotten and owes the write, or reads the claim's row again where the
// store refused a try, so no later write records the session again, and the same request asked again answers its
// receipt only once the change is stored.
var ErrForgetUnconfirmed = errors.New("the store did not confirm that the claim's session is forgotten")

// ForgetSession leaves the recorded session of a claim that runs nothing behind and starts nothing: the next
// start begins a new session, and that session's registration names none to take messages over from. It keeps the
// abandoned session's record, the claim's session names and its budgets. Expected names the session, so a request
// made on an older reading of the claim forgets no other, and a request asked again answers the same receipt.
func (m *Machine) ForgetSession(ctx context.Context, by Asker, expected string) (string, error) {
	m.mu.Lock()
	defer m.unlock()
	m.section = "ForgetSession"
	if err := m.rereadWait(); err != nil {
		return "", err
	}
	why, err := forgottenBy(by)
	if err != nil {
		return "", err
	}
	m.repair(ctx)
	forgotten := expected != "" && m.claim.Session != expected && m.claim.Abandoned.Session == expected && m.claim.Abandoned.NoHandover
	switch {
	case forgotten && (m.refusal != nil || m.owedWrite != nil):
		return "", ErrForgetUnconfirmed
	case m.refusal != nil:
		return "", m.refusal.err
	case forgotten:
		return expected, nil
	}
	if reason := m.forgetRefusal(expected); reason != "" {
		return "", &RefusedError{State: m.claim.State, Request: forgetRequest, Reason: reason}
	}
	if until, waits := m.writesWait(); waits {
		return "", writesHeldUntil(until)
	}
	if err := m.mayForget(ctx, forgetRequest); err != nil {
		return "", err
	}

	abandoned := m.abandonedSession(why)
	abandoned.NoHandover = true
	c := m.stored()
	forgetStored(&c, abandoned)
	c.authorizeFreshCodexLaunch()
	unknown := false
	err = m.writeClaim(ctx, func(ctx context.Context) (bool, error) {
		over, err := m.deps.Store.PutClaim(ctx, c)
		unknown = err != nil && (unknown || errors.Is(err, pg.ErrCommitOutcomeUnknown))
		return over, err
	})
	if reread := writeFailureOf(err) == WriteRefused; err != nil && (!unknown || reread) {
		m.recorded(ctx, err)
		err = m.writeFailed("PutClaim", err)
		if unknown {
			return "", fmt.Errorf("%w: %w", ErrForgetUnconfirmed, err)
		}
		return "", err
	}
	m.forget(abandoned)
	m.claim.SessionRun = c.SessionRun
	m.recorded(ctx, err)
	if unknown {
		m.oweWrite("PutClaim", err)
		return "", fmt.Errorf("%w: %w", ErrForgetUnconfirmed, err)
	}
	m.confirmWork(c.WorkAdvance)
	m.rowState = c.State
	m.log.Info("supervise: the claim's recorded session is left behind with no start and no handover of its messages",
		"by", string(by), "session", expected, "state", m.claim.State)
	return expected, nil
}

func (m *Machine) forgetRefusal(expected string) string {
	switch {
	case !m.claim.RunsNothing() || m.claim.Locator != nil:
		return "its agent runs or is being started, and only the session of an agent that runs nothing is forgotten"
	case m.stopUnconfirmed:
		return "the end of its last process is not confirmed"
	case m.relaunch != nil || m.wake != nil || !m.claim.OwedStartSince().IsZero():
		return "a start of its agent waits"
	case m.claim.Pending != nil:
		return "it holds a task its agent has not finished"
	case m.owedWrite != nil || m.unsaved:
		return "an earlier write of it is not stored yet"
	case expected == "" || m.claim.Session != expected:
		return "it does not record the session the request names"
	}
	return ""
}
