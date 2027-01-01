package conversationkit

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

func CommentReplay(s *core.Server) core.KeyedReplay {
	return core.ReplayRecovered(s, Of(s).ReplayComment)
}
