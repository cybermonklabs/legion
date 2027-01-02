package api

import (
	"context"
	"errors"
	"fmt"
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

// Register registers session for generation of token's launch, as the registration route registers a
// session whose boot token names that launch and that supplies no transcript: the daemon must hold agent
// run generation of the claim, and the claim must be supervised, a worker's, and of a role the plugin
// contract reads. The harness's link is enrolled for token, so it takes no boot token. The error of a
// refusal says why, as the route's answer would.
func (g *Registrations) Register(ctx context.Context, token claim.Token, generation uint64, session string,
	pluginContract int) (claim.RegisterResponse, error) {
	s := g.server.Load()
	if s == nil {
		return claim.RegisterResponse{}, errors.New("register refused: the daemon's API does not serve yet")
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
		func(answer error) { early = answer })
	if !ended {
		if early == nil {
			early = fmt.Errorf("register refused: %s answered before its decision ended", token)
		}
		return claim.RegisterResponse{}, early
	}
	defer decided()
	if err != nil {
		return claim.RegisterResponse{}, err
	}
	return registered, nil
}
