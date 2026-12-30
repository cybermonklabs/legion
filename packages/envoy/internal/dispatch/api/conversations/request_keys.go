package conversations

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func issueMessageReplay(s *core.Server) core.KeyedReplay {
	return core.ReplayRecovered(s, (&Server{Server: s}).replayIssueMessage)
}
