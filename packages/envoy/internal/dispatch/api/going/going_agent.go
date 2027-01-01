package going

import (
	"context"
	"crypto/rand"
	"fmt"
	"maps"
	"net"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
)

const (
	goingCallSlots           = core.GoingCallSlots
	goingPlannerDecisionTime = 10 * time.Second
)

func (s *Server) ListenAgentAtItsDirectory(runtime string) (*core.AgentListener, error) {
	return s.listenAgentAt(runtime, false)
}

func (s *Server) ListenPlannerAtItsDirectory(runtime string) (*core.AgentListener, error) {
	return s.listenAgentAt(runtime, true)
}

func (s *Server) listenAgentAt(runtime string, plans bool) (*core.AgentListener, error) {
	if runtime == "" {
		runtime = os.TempDir()
	}
	dir, err := os.MkdirTemp(runtime, "dispatch-agent-")
	if err != nil {
		return nil, fmt.Errorf("create the agent socket directory: %w", err)
	}
	listener, err := net.Listen("unix", filepath.Join(dir, "agent.sock"))
	if err != nil {
		_ = os.Remove(dir)
		return nil, fmt.Errorf("listen for the agent: %w", err)
	}
	secret := make([]byte, agentwire.SecretSize)
	_, _ = rand.Read(secret)
	ctx, cancel := context.WithCancel(context.WithoutCancel(s.Lifetime))
	a := &core.AgentListener{S: s.Server, Dir: dir, Listener: listener, SecretForAPI: secret, Ctx: ctx,
		Cancel: cancel, Closed: make(chan struct{}), Slots: make(chan struct{}, goingCallSlots), Plans: plans,
		Web: core.NewGoingWebReader()}
	if plans {
		a.DecisionTime = goingPlannerDecisionTime
	}
	go a.Accept()
	return a, nil
}

func goingReasonDispatchWrote(reason string) bool {
	if reason == core.GoingEndUnknown || reason == goingStoppedByPerson || reason == goingSupersededByPerson || goingrun.DispatchReason(reason) {
		return true
	}
	for _, code := range slices.Concat(core.GoingGrantEndCodes, core.GoingBoundCodes, slices.Collect(maps.Keys(core.GoingEndWords))) {
		for level := range goingrun.Levels {
			if words, _ := core.GoingEndReason(code, level); words == reason {
				return true
			}
		}
	}
	return false
}
