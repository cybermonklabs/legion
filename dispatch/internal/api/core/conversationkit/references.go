package conversationkit

import (
	"github.com/cybermonklabs/legion/dispatch/internal/refs"
)

func (s *Server) questionSources() refs.QuestionSources {
	return refs.QuestionSources{Blocks: s.QuestionBlocksCache, Hooks: s.QuestionMapHooks}
}
