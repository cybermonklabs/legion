package humaserve

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/platform/refusalform"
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
	apirefusal.Forwards(routing.WriteError, (*errorWriters).write)
}

func (writers *errorWriters) write(w http.ResponseWriter, r *http.Request, err error) {
	if !refused(w, r, err) {
		writers.server.WriteHandlerError(w, r, err)
	}
}

func refused(w http.ResponseWriter, r *http.Request, err error) bool {
	problem, ok := errors.AsType[*routing.Problem](err)
	if !ok {
		return false
	}
	note(w, r, problem)
	for name, values := range problem.GetHeaders() {
		w.Header()[http.CanonicalHeaderKey(name)] = slices.Clone(values)
	}
	form := problem.ContentType("")
	if form != refusalform.ProblemContentType {
		routing.WriteJSON(w, problem.GetStatus(), problem.Body())
		return true
	}
	w.Header().Set("Content-Type", form)
	w.WriteHeader(problem.GetStatus())
	if err := json.NewEncoder(w).Encode(problem.Body()); err != nil {
		slog.Warn("dispatch: write json failed", apirefusal.LogFields(err)...)
	}
	return true
}

func note(w http.ResponseWriter, r *http.Request, problem *routing.Problem) {
	code, known := apicode.ByName(problem.Code())
	if known {
		name, _, answers := apirefusal.VersionPair(core.RequestRefusalForm(r), code)
		known = answers && name == problem.Code()
	}
	if !known {
		accesslog.NoteRefusal(w, problem.Code())
		return
	}
	callStatus := 0
	if code.StatusFromCall() {
		callStatus = problem.GetStatus()
	}
	apirefusal.Note(w, r, code, problem.Code(), callStatus)
}

// Authorize runs check, a check that a module holds a request to before its operation's handler, and
// reports whether it lets the request go on. An error of check answers the request on w as the same
// error of the handler would; own are the module's writers, as NewRequest takes them.
func Authorize(server *core.Server, w http.ResponseWriter, r *http.Request, check func(context.Context, *routing.Request) error, own ...OwnWriter) bool {
	err := check(r.Context(), NewRequest(server, r, own...))
	if err == nil {
		return true
	}
	if !refused(w, r, err) {
		(&errorWriters{server: server, own: own}).answer(w, r, err)
	}
	return false
}

func (writers *errorWriters) problem(outer http.ResponseWriter, r *http.Request, err error) *routing.Problem {
	if problem, ok := errors.AsType[*routing.Problem](err); ok {
		return problem
	}
	answer := &core.ErrorAnswer{Outer: outer, HeaderForAPI: http.Header{}, Status: http.StatusOK}
	writers.answer(answer, r, err)
	if !answer.Code.IsZero() {
		apirefusal.RecordCode(outer, answer.Code, answer.CallStatus)
	}
	if refusal, ok := errors.AsType[*apicode.Refused](err); ok && refusal.Code == answer.Code {
		nameInput(answer, refusal.Input)
	}
	return problemIn(answer)
}

func nameInput(answer *core.ErrorAnswer, input string) {
	if input == "" || !refusalform.IsProblem(answer.HeaderForAPI) {
		return
	}
	members, err := apirefusal.ObjectMembers(answer.Body.Bytes())
	if err != nil {
		return
	}
	name, _ := json.Marshal(input)
	answer.Body.Reset()
	answer.Body.Write(append(apirefusal.JoinMembers(append(members, apirefusal.Member{Name: "input", Value: name})), '\n'))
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
	if _, unknown := errors.AsType[*routing.QueryKeyUnknownError](err); unknown {
		requestkit.Of(writers.server).WriteV2DecodeError(w, r, err)
		return
	}
	for _, own := range writers.own {
		if own(w, r, err) {
			return
		}
	}
	writers.server.WriteHandlerError(w, r, err)
}

func problemIn(answer *core.ErrorAnswer) *routing.Problem {
	body := json.RawMessage(answer.Body.Bytes())
	var refusal refusalform.ErrorBody
	_ = json.Unmarshal(body, &refusal)
	form := refusalform.V2
	if answer.HeaderForAPI.Get("Content-Type") == refusalform.ProblemContentType {
		form = refusalform.V2Problem
	}
	answer.HeaderForAPI.Del("Content-Type")
	return routing.NewProblem(answer.Status, refusal.Code, refusal.Error, body, answer.HeaderForAPI).In(form)
}
