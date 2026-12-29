package sandbox

import (
	"context"
	"crypto/rand"
	"fmt"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// AgentConnection is the number of the connection the pod's launcher has now, which rises with each
// connection it opens. It says connected only while that launcher runs the generation asked for.
func (r *Runtime) AgentConnection(token claim.Token, podUID string, generation uint64) (uint64, bool) {
	session := r.launchers.agentSession(token, podUID, generation)
	if session == nil {
		return 0, false
	}
	return session.sequence, true
}

// AgentTurn says whether the agent of that run is in a turn, from the open conversation the launcher
// reports in its state. It says connected only while that launcher runs the generation asked for.
func (r *Runtime) AgentTurn(token claim.Token, podUID string, generation uint64) (open bool, connected bool) {
	session := r.launchers.agentSession(token, podUID, generation)
	if session == nil {
		return false, false
	}
	session.mu.Lock()
	defer session.mu.Unlock()
	child := session.state.Child
	return child != nil && child.Agent != nil && child.Agent.Turn != "", true
}

func (r *Runtime) AgentEnrollment(ctx context.Context, token claim.Token, podUID string, generation uint64, enrollmentID string) error {
	frame := shimwire.AgentSecretsEnrollment{ID: rand.Text(), EnrollmentID: enrollmentID, Generation: generation}
	answer, err := r.agentRequest(ctx, token, podUID, generation, frame, frame.ID)
	if err != nil {
		return fmt.Errorf("hand the enrollment of %s to its launcher: %w", token, err)
	}
	result, ok := answer.(shimwire.AgentSecretsEnrollmentResult)
	switch {
	case !ok:
		return fmt.Errorf("hand the enrollment of %s to its launcher: it answered %T", token, answer)
	case !result.OK:
		return fmt.Errorf("hand the enrollment of %s to its launcher: %s", token, result.Error)
	}
	return nil
}

func (r *Runtime) AgentPodToken(ctx context.Context, token claim.Token, podUID string, generation uint64) (string, error) {
	frame := shimwire.AgentSecretsToken{ID: rand.Text(), Generation: generation}
	answer, err := r.agentRequest(ctx, token, podUID, generation, frame, frame.ID)
	if err != nil {
		return "", fmt.Errorf("read the projected token of %s from its launcher: %w", token, err)
	}
	result, ok := answer.(shimwire.AgentSecretsTokenResult)
	switch {
	case !ok:
		return "", fmt.Errorf("read the projected token of %s from its launcher: it answered %T", token, answer)
	case !result.OK:
		return "", fmt.Errorf("read the projected token of %s from its launcher: %w: %s", token, runtime.ErrTokenRefused, result.Error)
	}
	return result.PodToken, nil
}

// agentRequest sends a line of an agent run to the launcher that runs it, and to no other. A
// launcher that runs another generation, another pod or no agent program at all never gets it: it
// does not know the line, and an unknown line ends its connection.
func (r *Runtime) agentRequest(ctx context.Context, token claim.Token, podUID string, generation uint64,
	frame shimwire.Frame, id string,
) (shimwire.Frame, error) {
	session := r.launchers.agentSession(token, podUID, generation)
	if session == nil {
		return nil, fmt.Errorf("no launcher of %s runs generation %d in pod %s with an agent program", token, generation, podUID)
	}
	answer, _, err := r.launchers.requestSession(ctx, session, frame, id)
	return answer, err
}

func (d *launchers) agentSession(token claim.Token, podUID string, generation uint64) *launcherSession {
	d.mu.Lock()
	session := d.sessions[token]
	d.mu.Unlock()
	if session == nil || session.podUID != podUID || len(session.agentPrograms) == 0 {
		return nil
	}
	session.mu.Lock()
	defer session.mu.Unlock()
	if session.closed {
		return nil
	}
	select {
	case <-session.ready:
	default:
		return nil
	}
	if session.state.Child == nil || session.state.Child.Generation != generation {
		return nil
	}
	return session
}
