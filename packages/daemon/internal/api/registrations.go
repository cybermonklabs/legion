package api

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// harnessAgent is the agent that a registration through Registrations names in the daemon's log.
const harnessAgent = "go-harness"

// Registrations registers the sessions of the Go harness's enrolled links through the registration route's
// own decision, registerWorker. NewServer binds it to its server, and until then Register refuses. A nil
// Registrations binds nothing.
type Registrations struct {
	server atomic.Pointer[server]
}

// NewRegistrations returns a Registrations that no server has bound yet.
func NewRegistrations() *Registrations {
	return &Registrations{}
}

func (g *Registrations) bind(s *server) {
	if g != nil {
		g.server.Store(s)
	}
}

// ErrAnswered means the claim's machine answered the registration before its decision ended, and Register
// handed that answer to deliver, which has sent it. The registration's error wraps it beside the machine's
// own answer. The caller has already answered its peer and must send nothing more for that registration.
var ErrAnswered = errors.New("register: the answer was delivered before the decision ended")

// Register registers session for generation of token's launch, as the registration route registers a
// session whose boot token names that launch and that supplies no transcript: the daemon must hold agent
// run generation of the claim, and the claim must be supervised, a worker's, and of a role the plugin
// contract reads. session is required, as sessionId is on the route. The harness's link is enrolled for
// token, so it takes no boot token. The error of a refusal says why, as the route's answer would.
//
// deliver answers the caller's peer where the machine answers before its decision ends, as the route
// writes and flushes its early answer: it must have sent the answer before it returns, since the decision
// goes on as soon as it does. Register then returns an error that wraps ErrAnswered. deliver must not be
// nil: a caller that cannot answer early cannot register.
func (g *Registrations) Register(ctx context.Context, token claim.Token, generation uint64, session string,
	pluginContract int, deliver func(answer error)) (claim.RegisterResponse, error) {
	s := g.server.Load()
	if s == nil {
		return claim.RegisterResponse{}, errors.New("register refused: the daemon's API does not serve yet")
	}
	if deliver == nil {
		return claim.RegisterResponse{}, errors.New("register refused: the caller of the registration cannot answer early")
	}
	if strings.TrimSpace(session) == "" {
		return claim.RegisterResponse{}, errors.New("register refused: the registration carries no session")
	}
	if s.agentRun == nil || !s.agentRun(token, generation) {
		return claim.RegisterResponse{}, fmt.Errorf("register refused: the daemon does not hold agent run generation %d of %s", generation, token)
	}
	m, supervised := s.supervisor.Machine(token)
	if !supervised {
		return claim.RegisterResponse{}, fmt.Errorf("register refused: the daemon does not supervise %s", token)
	}
	c := m.Claim()
	if c.Role == claim.RoleController {
		return claim.RegisterResponse{}, fmt.Errorf("register refused: %s is the controller, which no harness runs", token)
	}
	launch := BootToken{Claim: token, Generation: generation}
	if refusal, refused := s.planRoleRefusal(c, launch, pluginContract); refused {
		return claim.RegisterResponse{}, errors.New(refusal)
	}
	deciding, decided := s.decisionFrom(ctx, token)
	var early error
	registered, ended, err := s.registerWorker(deciding, decided, m, launch, session, "", harnessAgent, pluginContract,
		func(answer error) {
			early = answer
			deliver(answer)
		})
	if !ended {
		if early == nil {
			early = fmt.Errorf("register refused: %s answered before its decision ended", token)
		}
		return claim.RegisterResponse{}, errors.Join(ErrAnswered, early)
	}
	defer decided()
	if err != nil {
		return claim.RegisterResponse{}, err
	}
	return registered, nil
}
