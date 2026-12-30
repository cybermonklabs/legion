package api

import (
	"context"
	"encoding/json"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/going/question"
)

type lineDecide func(ctx context.Context, state json.RawMessage, questions map[string]agentloop.Question) (map[string]agentloop.Decision, error)

func (s *server) readLine(ctx context.Context, decide lineDecide, words string, page going.Page) (reading question.Reading) {
	defer s.surviveChange("read the first line", "", func() { reading = question.Reading{} })
	found, err := decide(ctx, question.LineState(words, page), question.LineQuestions())
	if err != nil {
		return question.Reading{}
	}
	return question.ReadLine(found)
}
