package api

import (
	"context"
	"encoding/json"

	"github.com/sjawhar/envoy/going/question"
	"github.com/sjawhar/envoy/internal/dispatch/changeplan"
)

func (s *server) readLine(ctx context.Context, decide changeplan.Decide, request changeplan.Request) question.Reading {
	writes, asks := make(chan *question.Writes, 1), make(chan *bool, 1)
	go func() {
		defer s.surviveChange("read what a first line changes", "", func() { writes <- nil })
		wants, err := changeplan.ReadWants(ctx, decide, request)
		if err != nil {
			writes <- nil
			return
		}
		writes <- &question.Writes{Create: wants.Create, Change: wants.Change}
	}()
	go func() {
		defer s.surviveChange("read whether a first line asks", "", func() { asks <- nil })
		state, _ := json.Marshal(map[string]string{"request": request.Words})
		found, err := decide(ctx, state, question.AsksQuestions())
		if err != nil {
			asks <- nil
			return
		}
		asked := question.Asks(found)
		asks <- &asked
	}()
	return question.Reading{Writes: <-writes, Asks: <-asks}
}
