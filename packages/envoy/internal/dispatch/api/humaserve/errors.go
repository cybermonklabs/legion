package humaserve

import (
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"runtime"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// OwnWriter answers err where it is of the one type that the writer knows, and reports whether it
// was. A typed handler's error does not say which of the server's writers it is for, so each writer
// is asked in turn before the one that answers every error.
type OwnWriter func(w http.ResponseWriter, r *http.Request, err error) bool

type errorWriters struct {
	server *core.Server
	own    []OwnWriter
}

func init() {
	for _, writer := range []any{routing.WriteError, (*errorWriters).write} {
		core.HandlerErrorWriters[runtime.FuncForPC(reflect.ValueOf(writer).Pointer()).Name()] = true
	}
}

func (writers *errorWriters) write(w http.ResponseWriter, r *http.Request, err error) {
	if problem, ok := errors.AsType[*routing.Problem](err); ok {
		for name, values := range problem.GetHeaders() {
			w.Header()[http.CanonicalHeaderKey(name)] = slices.Clone(values)
		}
		routing.WriteJSON(w, problem.GetStatus(), problem.Body())
		return
	}
	writers.server.WriteHandlerError(w, r, err)
}

func (writers *errorWriters) problem(outer http.ResponseWriter, r *http.Request, err error) *routing.Problem {
	if problem, ok := errors.AsType[*routing.Problem](err); ok {
		return problem
	}
	answer := newAnswer(outer)
	writers.answer(answer, r, err)
	return problemIn(answer)
}

func (writers *errorWriters) answer(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, identity.ErrNoIdentity) || errors.Is(err, identity.ErrSignInUnavailable) {
		writers.server.WriteAuthenticationError(w, r, err)
		return
	}
	if _, refilling := errors.AsType[*envoy.RefillingError](err); refilling || errors.Is(err, envoy.ErrUnavailable) {
		writers.server.WriteEnvoyError(w, r, err)
		return
	}
	for _, own := range writers.own {
		if own(w, r, err) {
			return
		}
	}
	writers.server.WriteHandlerError(w, r, err)
}

func newAnswer(outer http.ResponseWriter) *core.ErrorAnswer {
	return &core.ErrorAnswer{Outer: outer, HeaderForAPI: http.Header{}, Status: http.StatusOK}
}

func problemIn(answer *core.ErrorAnswer) *routing.Problem {
	body := json.RawMessage(answer.Body.Bytes())
	var refusal routing.ErrorBody
	_ = json.Unmarshal(body, &refusal)
	answer.HeaderForAPI.Del("Content-Type")
	return routing.NewProblem(answer.Status, refusal.Code, refusal.Error, body, answer.HeaderForAPI)
}
