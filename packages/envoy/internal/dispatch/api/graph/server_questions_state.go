package graph

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
)

func RegisterQuestionsState(s *core.Server, deps core.Deps) {
	s.QuestionMapSeal = NewQuestionMapETagSeal(deps.QuestionMapETagKeys)
	s.QuestionBlocksCache = refs.DefaultQuestionBlocksCache()
}
