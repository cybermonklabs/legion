package conversationkit

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
)

func (s *Server) questionSources() refs.QuestionSources {
	return refs.QuestionSources{Blocks: s.QuestionBlocksCache, Hooks: s.QuestionMapHooks}
}
