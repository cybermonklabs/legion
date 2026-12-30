package access

import (
	"time"

	"github.com/sjawhar/envoy/internal/contracts"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func agentMessageReplay(s *core.Server) core.KeyedReplay {
	return core.ReplayRecovered(s, (&Server{Server: s}).replayAgentMessage)
}
func broadcastReplay(s *core.Server) core.KeyedReplay {
	return core.ReplayRecovered(s, (&Server{Server: s}).replayBroadcast)
}

func (s *Server) KeyedRunLimit() time.Duration {
	if s.RequestKeyRunLimit > 0 {
		return s.RequestKeyRunLimit
	}
	return contracts.IdempotencyRunLimit
}
