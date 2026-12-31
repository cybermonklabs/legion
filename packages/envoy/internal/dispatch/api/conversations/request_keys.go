package conversations

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

func agentMessageReplay(s *core.Server) core.KeyedReplay {
	return core.ReplayRecovered(s, (&Server{Server: s}).replayAgentMessage)
}
func broadcastReplay(s *core.Server) core.KeyedReplay {
	return core.ReplayRecovered(s, (&Server{Server: s}).replayBroadcast)
}
func issueMessageReplay(s *core.Server) core.KeyedReplay {
	return core.ReplayRecovered(s, (&Server{Server: s}).replayIssueMessage)
}
