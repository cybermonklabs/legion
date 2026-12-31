package going

import (
	"context"
	"crypto/rand"

	"fmt"

	"net"
	"os"
	"path/filepath"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

const (
	goingCallSlots = core.GoingCallSlots
)

func (s *Server) ListenAgentAtItsDirectory(runtime string) (*core.AgentListener, error) {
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
		Cancel: cancel, Closed: make(chan struct{}), Slots: make(chan struct{}, goingCallSlots)}
	if !s.AgentListeners.Go(a.Accept) {
		cancel()
		_ = listener.Close()
		_ = os.Remove(dir)
		return nil, core.ErrShuttingDown
	}
	return a, nil
}
