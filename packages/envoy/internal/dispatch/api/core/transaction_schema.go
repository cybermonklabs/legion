package core

import (
	"context"
	"errors"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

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
		s.Hooks.afterDecodedWriteStep()
		staged := attempted{answer: answer, value: value, violations: violations}
		if answer.Code == apicode.StaleEpoch {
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
	made.answer.SendForAPI()
	return made.value
}

// UnderWriteSchema is UnderDecodedWriteSchema for a step that returns its answer or its refusal, as a typed
// operation's handler does. It gives those of the last attempt.
func UnderWriteSchema[T any](s *Server, ctx context.Context, step func(context.Context) (T, error)) (T, error) {
	type attempted struct {
		value      T
		violations func()
	}
	made, err := docs.UnderTransactionSchema(withFirstAnswers(ctx), func(ctx context.Context) (attempted, error) {
		ctx, violations := apirefusal.HoldViolations(context.WithValue(ctx, decodedWriteSchemaKey{}, true))
		value, err := step(ctx)
		s.Hooks.afterDecodedWriteStep()
		return attempted{value, violations}, err
	})
	if made.violations != nil {
		made.violations()
	}
	return made.value, err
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
