package graph

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

func RegisterQuestionsState(s *core.Server, deps core.Deps) {
	s.QuestionMapSeal = NewQuestionMapETagSeal(deps.QuestionMapETagKeys)
	s.QuestionBlocksCache = refs.DefaultQuestionBlocksCache().ReadingWith(deps.Texts)
}
