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

// InWriteSchema is UnderDecodedWriteSchema for a write that returns its answer: an operation that Huma
// reads runs its step here. An install of a block schema that overtakes the step runs it again, with
// its refusal, and only the run that answers reports the codes that its route does not declare. A
// step that the Legion fence refuses has run for the last time, whichever refusal it returns.
func InWriteSchema[T any](ctx context.Context, s *Server, step func(context.Context) (T, error)) (T, error) {
	type attempted struct {
		answer     T
		refusal    error
		violations func()
	}
	made, err := docs.UnderTransactionSchema(withFirstAnswers(ctx), func(ctx context.Context) (attempted, error) {
		ctx, violations := apirefusal.HoldViolations(context.WithValue(ctx, decodedWriteSchemaKey{}, true))
		answer, refusal := step(ctx)
		s.Hooks.afterDecodedWriteStep()
		staged := attempted{answer: answer, refusal: refusal, violations: violations}
		var refused *apicode.Refused
		if errors.As(refusal, &refused) && refused.Code == apicode.StaleEpoch || refusal != nil && FenceRefusal(ctx) != nil {
			return staged, store.ErrFenceRefused
		}
		return staged, refusal
	})
	if made.violations == nil {
		return made.answer, err
	}
	made.violations()
	return made.answer, made.refusal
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
