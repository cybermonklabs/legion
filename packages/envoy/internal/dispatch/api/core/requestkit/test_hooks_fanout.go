//go:build testhooks

package requestkit

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/pglisten"
)

func (s *Server) StartTestHooks(lifetime context.Context) {
	if s.Deps.TestHooks.Enabled && s.Deps.Store != nil {
		s.Hooks.Fanout = StartTestHookFanout(s.Server, lifetime)
	}
}

func (s *Server) WaitTestHooks() {
	if s.Hooks.Fanout != nil {
		s.Hooks.Fanout.Wait()
	}
}

func StartTestHookFanout(s *core.Server, lifetime context.Context) *core.TestHookFanout {
	fanout := &core.TestHookFanout{
		Server:   s,
		Lifetime: lifetime,
		Partial:  map[string]*core.TestHookParts{},
		Waiting:  map[string]*core.TestHookWait{},
	}
	listener := &pglisten.Listener{
		Owner:    "dispatch",
		Dial:     fanout.Dial,
		Channels: []string{core.TestHooksChannel, core.TestHookAcksChannel, processes.DeregisteredChannel},
		OnNotify: fanout.OnNotify,
	}
	fanout.Running.Add(1)
	go func() { defer fanout.Running.Done(); listener.Run(lifetime) }()
	return fanout
}
