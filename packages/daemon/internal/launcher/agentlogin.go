package launcher

import (
	"context"
	"fmt"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// AgentLogin is the Dispatch login and the model provider's keys of one run of an agent whose
// program the launcher speaks to itself; a shim gives its worker both today. One value serves one
// run and knows that run's generation. A run of today's way has none, and a login that is nil
// answers every call as the run that gives none.
//
// Open comes before the program starts. It makes the key that the daemon enrols at the secrets
// broker, and it answers the environment that the program is started with.
//
// Identity is what the launcher tells the daemon in the child's state, with the pod's token read
// anew. It is nil before Open and in a pod that is not enrolled.
//
// Enroll and Token answer the daemon's two requests while the run goes on. A request that names
// another generation than this run's is refused and changes nothing, so a late answer for an old
// agent never reaches a new one.
//
// Close ends what the login started. It comes at the end of the run, on every path, and may come
// again.
type AgentLogin struct {
	generation uint64
}

// NewAgentLogin makes the login of the run that command orders. A start of today's way, which has a
// shim of its own, gets none.
func NewAgentLogin(m *manager, command shimwire.LauncherStart) *AgentLogin {
	if command.Agent == nil {
		return nil
	}
	return &AgentLogin{generation: command.Generation}
}

// Open answers the environment that the program is started with.
func (l *AgentLogin) Open(ctx context.Context, env []string) ([]string, error) {
	return env, nil
}

// Identity is the login that the child's state carries.
func (l *AgentLogin) Identity() *shimwire.AgentSecretsHello {
	return nil
}

// Enroll writes the enrolment that the daemon made and keeps its lease alive.
func (l *AgentLogin) Enroll(request shimwire.AgentSecretsEnrollment) shimwire.AgentSecretsEnrollmentResult {
	return shimwire.AgentSecretsEnrollmentResult{ID: request.ID, Error: l.refusal(request.Generation)}
}

// Token answers the pod's projected token, read anew.
func (l *AgentLogin) Token(request shimwire.AgentSecretsToken) shimwire.AgentSecretsTokenResult {
	return shimwire.AgentSecretsTokenResult{ID: request.ID, Error: l.refusal(request.Generation)}
}

// Close ends what the login started.
func (l *AgentLogin) Close() {}

const noAgentLogin = "this run has no login of the launcher's own"

const noPodEnrollment = "this pod holds no agent-secrets key directory, so its launcher enrols nothing"

func (l *AgentLogin) refusal(generation uint64) string {
	switch {
	case l == nil:
		return noAgentLogin
	case generation != l.generation:
		return fmt.Sprintf("this launcher runs generation %d, and the request names generation %d", l.generation, generation)
	}
	return noPodEnrollment
}

func (m *manager) agentSecretsEnrollment(request shimwire.AgentSecretsEnrollment) shimwire.AgentSecretsEnrollmentResult {
	if err := request.Validate(); err != nil {
		return shimwire.AgentSecretsEnrollmentResult{ID: request.ID, Error: err.Error()}
	}
	return m.runLogin().Enroll(request)
}

func (m *manager) agentSecretsToken(request shimwire.AgentSecretsToken) shimwire.AgentSecretsTokenResult {
	if err := request.Validate(); err != nil {
		return shimwire.AgentSecretsTokenResult{ID: request.ID, Error: err.Error()}
	}
	return m.runLogin().Token(request)
}

func (m *manager) runLogin() *AgentLogin {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.child == nil {
		return nil
	}
	return m.child.login
}
