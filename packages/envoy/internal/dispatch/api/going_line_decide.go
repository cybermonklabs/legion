package api

import (
	"context"
	"encoding/json"

	"github.com/sjawhar/envoy/going/question"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/changeplan"
)

// ReadLine reads the words with the two typed decisions the first line needs, at the same time:
// what the words would write, and whether they ask a question. The caller bounds the time, and
// question.FirstLine turns the reading into the line. A decision that fails, panics or runs out of
// time is left unread, which FirstLine takes as not decided.
func ReadLine(ctx context.Context, decide changeplan.Decide, request changeplan.Request) question.Reading {
	return (&server{Server: &core.Server{}}).readLine(ctx, decide, request)
}

func (s *server) readLine(ctx context.Context, decide changeplan.Decide, request changeplan.Request) question.Reading {
	type asked struct{ asks, alone *bool }
	writes, asks := make(chan *question.Writes, 1), make(chan asked, 1)
	go func() {
		defer s.SurviveChange("read what a first line changes", "", func() { writes <- nil })
		wants, err := changeplan.ReadWants(ctx, decide, request)
		if err != nil {
			writes <- nil
			return
		}
		writes <- &question.Writes{Create: wants.Create, Change: wants.Change}
	}()
	go func() {
		defer s.SurviveChange("read whether a first line asks", "", func() { asks <- asked{} })
		state, _ := json.Marshal(map[string]string{"request": request.Words})
		found, err := decide(ctx, state, question.AsksQuestions())
		if err != nil {
			asks <- asked{}
			return
		}
		asks <- asked{asks: new(question.Asks(found)), alone: new(question.Alone(found))}
	}()
	read := <-asks
	return question.Reading{Writes: <-writes, Asks: read.asks, Alone: read.alone}
}
