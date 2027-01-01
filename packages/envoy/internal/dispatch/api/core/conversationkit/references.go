package conversationkit

import (
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

func (s *Server) questionSources() refs.QuestionSources {
	return refs.QuestionSources{Blocks: s.QuestionBlocksCache, Hooks: s.QuestionMapHooks}
}
