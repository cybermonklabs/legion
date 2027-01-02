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

// WriteUnderSchema is what step gives under one version of the block schema. An install that
// overtakes a run which has committed nothing makes step run again, and the last run's value and
// error are the answer. So a run keeps nothing outside its transaction, and the document that step
// writes to is settled before the call: a settle commits a transaction of its own. Where step
// returns an error and the Legion fence has refused its run, the fence's refusal is the answer in
// place of that error, and step runs no more.
func WriteUnderSchema[T any](ctx context.Context, s *Server, step func(context.Context) (T, error)) (T, error) {
	return docs.UnderTransactionSchema(withFirstAnswers(ctx), func(ctx context.Context) (T, error) {
		made, err := step(context.WithValue(ctx, decodedWriteSchemaKey{}, true))
		s.Hooks.afterDecodedWriteStep()
		if refused := FenceRefusal(ctx); err != nil && refused != nil {
			return made, refused
		}
		return made, err
	})
}

func UnderDecodedWriteSchema[T any](s *Server, w http.ResponseWriter, r *http.Request, step func(http.ResponseWriter, *http.Request) T) T {
	type attempted struct {
		answer     *SchemaAnswer
		value      T
		violations func()
	}
	made, err := WriteUnderSchema(r.Context(), s, func(ctx context.Context) (attempted, error) {
		answer := &SchemaAnswer{HeldAnswer: HoldAnswer(w)}
		ctx, violations := apirefusal.HoldViolations(ctx)
		staged := attempted{answer: answer, value: step(answer, r.WithContext(ctx)), violations: violations}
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
