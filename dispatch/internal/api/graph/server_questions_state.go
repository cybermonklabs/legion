package graph

import (
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"

	"github.com/cybermonklabs/legion/dispatch/internal/refs"
)

func RegisterQuestionsState(s *core.Server, deps core.Deps) {
	s.QuestionMapSeal = NewQuestionMapETagSeal(deps.QuestionMapETagKeys)
	s.QuestionBlocksCache = refs.DefaultQuestionBlocksCache()
}
