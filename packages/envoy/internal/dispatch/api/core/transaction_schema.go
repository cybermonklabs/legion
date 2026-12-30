package core

import (
	"context"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

type decodedWriteSchemaKey struct{}

func DecodedWriteSchema(r *http.Request) bool {
	held, _ := r.Context().Value(decodedWriteSchemaKey{}).(bool)
	return held
}

type SchemaAnswer struct {
	*HeldAnswer
	request   http.ResponseWriter
	json      any
	holdsJSON bool
}

// Unwrap gives http.ResponseController and accesslog.MarkClosedByClient the request's own writer.
func (answer *SchemaAnswer) Unwrap() http.ResponseWriter { return answer.request }

func (answer *SchemaAnswer) WriteJSON(status int, body any) {
	if answer.status != 0 {
		return
	}
	answer.status, answer.json, answer.holdsJSON = status, body, true
}

func (answer *SchemaAnswer) send() {
	if !answer.holdsJSON {
		answer.Send(answer.request)
		return
	}
	answer.sendHead(answer.request)
	WriteJSON(answer.request, answer.status, answer.json)
}

func UnderDecodedWriteSchema[T any](s *Server, w http.ResponseWriter, r *http.Request, step func(http.ResponseWriter, *http.Request) T) T {
	type attempted struct {
		answer *SchemaAnswer
		value  T
	}
	made, err := docs.UnderTransactionSchema(withFirstAnswers(r.Context()), func(ctx context.Context) (attempted, error) {
		answer := &SchemaAnswer{HeldAnswer: HoldAnswer(w), request: w}
		ctx = context.WithValue(ctx, decodedWriteSchemaKey{}, true)
		value := step(answer, r.WithContext(ctx))
		if s.DecodedWriteStepped != nil {
			s.DecodedWriteStepped()
		}
		return attempted{answer: answer, value: value}, nil
	})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		var zero T
		return zero
	}
	made.answer.send()
	return made.value
}

// AnsweredUnderWriteSchema answers r with step under UnderDecodedWriteSchema and reports true. In a
// step's own request it runs nothing and reports false: a handler calls it first with itself as the
// step, returns on true, and does its work on false.
func (s *Server) AnsweredUnderWriteSchema(w http.ResponseWriter, r *http.Request, step func(http.ResponseWriter, *http.Request)) bool {
	if DecodedWriteSchema(r) {
		return false
	}
	s.UnderDecodedWriteSchema(w, r, step)
	return true
}

func (s *Server) UnderDecodedWriteSchema(w http.ResponseWriter, r *http.Request, step func(http.ResponseWriter, *http.Request)) {
	UnderDecodedWriteSchema(s, w, r, func(w http.ResponseWriter, r *http.Request) struct{} {
		step(w, r)
		return struct{}{}
	})
}
