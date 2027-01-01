package core

import (
	"context"
	"errors"
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/apirefusal"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

type decodedWriteSchemaKey struct{}

func DecodedWriteSchema(r *http.Request) bool {
	held, _ := r.Context().Value(decodedWriteSchemaKey{}).(bool)
	return held
}

type SchemaAnswer struct {
	*HeldAnswer
	json      any
	holdsJSON bool
}

func (answer *SchemaAnswer) WriteJSON(status int, body any) {
	if answer.status != 0 {
		return
	}
	answer.status, answer.json, answer.holdsJSON = status, body, true
}

func (answer *SchemaAnswer) send() {
	if !answer.holdsJSON {
		answer.Send()
		return
	}
	answer.sendHead()
	routing.WriteJSON(answer.outer, answer.status, answer.json)
}

func UnderDecodedWriteSchema[T any](s *Server, w http.ResponseWriter, r *http.Request, step func(http.ResponseWriter, *http.Request) T) T {
	type attempted struct {
		answer     *SchemaAnswer
		value      T
		violations func()
	}
	made, err := docs.UnderTransactionSchema(withFirstAnswers(r.Context()), func(ctx context.Context) (attempted, error) {
		answer := &SchemaAnswer{HeldAnswer: HoldAnswer(w)}
		ctx, violations := apirefusal.HoldViolations(context.WithValue(ctx, decodedWriteSchemaKey{}, true))
		value := step(answer, r.WithContext(ctx))
		if s.DecodedWriteStepped != nil {
			s.DecodedWriteStepped()
		}
		staged := attempted{answer: answer, value: value, violations: violations}
		if answer.code == apicode.StaleEpoch {
			return staged, store.ErrFenceRefused
		}
		return staged, nil
	})
	if err != nil && !errors.Is(err, store.ErrFenceRefused) {
		s.WriteHandlerError(w, r, err)
		var zero T
		return zero
	}
	made.violations()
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
