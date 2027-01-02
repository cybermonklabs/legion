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

func (s *Server) UnderDecodedWriteSchema(w http.ResponseWriter, r *http.Request, step func(http.ResponseWriter, *http.Request)) {
	type attempted struct {
		answer     *SchemaAnswer
		violations func()
	}
	made, err := docs.UnderTransactionSchema(withFirstAnswers(r.Context()), func(ctx context.Context) (attempted, error) {
		answer := &SchemaAnswer{HeldAnswer: HoldAnswer(w)}
		ctx, violations := apirefusal.HoldViolations(context.WithValue(ctx, decodedWriteSchemaKey{}, true))
		step(answer, r.WithContext(ctx))
		s.Hooks.afterDecodedWriteStep()
		staged := attempted{answer: answer, violations: violations}
		if answer.Code == apicode.StaleEpoch {
			return staged, store.ErrFenceRefused
		}
		return staged, nil
	})
	if err != nil && !errors.Is(err, store.ErrFenceRefused) {
		s.WriteHandlerError(w, r, err)
		return
	}
	made.violations()
	made.answer.SendForAPI()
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

// UnderRequestSchema is UnderDecodedWriteSchema for a step that returns its answer or its refusal and
// writes neither.
func UnderRequestSchema[T any](ctx context.Context, s *Server, step func(context.Context) (T, error)) (T, error) {
	return docs.UnderTransactionSchema(withFirstAnswers(ctx), func(ctx context.Context) (T, error) {
		made, err := step(ctx)
		s.Hooks.afterDecodedWriteStep()
		return made, err
	})
}
