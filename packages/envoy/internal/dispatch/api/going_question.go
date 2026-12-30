package api

import (
	"github.com/sjawhar/envoy/going/question"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var _ question.Run = core.QuestionWork{}

func (s *server) answersQuestions() bool {
	return s.PlansChanges() && s.AgentReads != nil
}
