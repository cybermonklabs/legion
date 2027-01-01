package api

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"mime"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/dispatchwire/invocations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/platform/refusalform"
)

func (s *server) addInvocationStepsToRefusals(route core.ApiRoute, handler http.HandlerFunc) http.HandlerFunc {
	if route.Version != core.ApiV2 || !core.KeyedMethod(route) {
		return handler
	}
	return func(w http.ResponseWriter, r *http.Request) {
		if input, err := parseInvocation(r); err != nil || input == nil {
			handler(w, r)
			return
		}
		answer := &invocationRefusalWriter{ResponseWriter: w}
		scope := new(core.RefusalScope)
		r = r.WithContext(context.WithValue(r.Context(), core.RefusalScopeKey{}, scope))
		handler(answer, r)
		if answer.holding {
			refusedStep := ""
			if scope.Passed {
				refusedStep = invocationStepKey(r)
			}
			if body, added := s.withInvocationRefusalSteps(r, answer.member, answer.body, refusedStep); added {
				answer.body = body
				answer.Header().Set("Content-Length", strconv.Itoa(len(body)))
			}
			_ = answer.release()
		}
	}
}

func noteRefusalGeneration(ctx context.Context, generation string) {
	if noted, ok := ctx.Value(core.RefusalScopeKey{}).(*core.RefusalScope); ok {
		noted.Generation = generation
	}
}

type invocationRefusalWriter struct {
	http.ResponseWriter
	status  int
	body    []byte
	member  string
	holding bool
}

func (w *invocationRefusalWriter) WriteHeader(status int) {
	if w.status != 0 {
		return
	}
	if status >= 100 && status < http.StatusOK && status != http.StatusSwitchingProtocols {
		w.ResponseWriter.WriteHeader(status)
		return
	}
	w.status = status
	if status >= http.StatusBadRequest && status < 600 {
		w.member, w.holding = invocationStepsMember(w.Header())
	}
	if !w.holding {
		w.ResponseWriter.WriteHeader(status)
	}
}

func (w *invocationRefusalWriter) Write(body []byte) (int, error) {
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	if !w.holding {
		return w.ResponseWriter.Write(body)
	}
	w.body = append(w.body, body...)
	return len(body), nil
}

func (w *invocationRefusalWriter) release() error {
	w.holding = false
	w.ResponseWriter.WriteHeader(w.status)
	if len(w.body) == 0 {
		return nil
	}
	_, err := w.ResponseWriter.Write(w.body)
	w.body = nil
	return err
}

func (w *invocationRefusalWriter) FlushError() error {
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	if w.holding {
		if err := w.release(); err != nil {
			return err
		}
	}
	return http.NewResponseController(w.ResponseWriter).Flush()
}

func (w *invocationRefusalWriter) Flush() { _ = w.FlushError() }

func (w *invocationRefusalWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (s *server) invocationRefusal(r *http.Request, answer *core.KeyedAnswer) ([]byte, bool) {
	if scope, ok := r.Context().Value(core.RefusalScopeKey{}).(*core.RefusalScope); ok {
		scope.Passed = answer.Passed
	}
	if answer.Passed || answer.FinalStatus() < http.StatusBadRequest || answer.FinalStatus() >= 600 {
		return nil, false
	}
	return s.withOtherInvocationSteps(r, answer.Header(), answer.Body.Bytes())
}

func (s *server) withOtherInvocationSteps(r *http.Request, header http.Header, body []byte) ([]byte, bool) {
	member, holds := invocationStepsMember(header)
	if !holds {
		return nil, false
	}
	return s.withInvocationRefusalSteps(r, member, body, invocationStepKey(r))
}

func invocationStepKey(r *http.Request) string {
	key, present, err := core.RequestKeyHeader(r)
	if !present || err != nil {
		return ""
	}
	return key.Logical
}

func invocationStepsMember(header http.Header) (member string, holds bool) {
	if header.Get("Content-Encoding") != "" {
		return "", false
	}
	if refusalform.IsProblem(header) {
		return refusalform.InvocationStepsMember(refusalform.V2Problem), true
	}
	mediaType, _, err := mime.ParseMediaType(header.Get("Content-Type"))
	if err == nil && (mediaType == "application/json" || strings.HasSuffix(mediaType, "+json")) {
		return refusalform.InvocationStepsMember(refusalform.V2), true
	}
	return "", false
}

func (s *server) withInvocationRefusalSteps(r *http.Request, member string, body []byte, excludeKey string) ([]byte, bool) {
	if s.Deps.Store == nil || s.Deps.Store.Pool == nil {
		return nil, false
	}
	var members map[string]json.RawMessage
	if json.Unmarshal(body, &members) != nil || members == nil {
		return nil, false
	}
	if _, exists := members[member]; exists {
		return nil, false
	}
	input, err := parseInvocation(r)
	if err != nil || input == nil {
		return nil, false
	}
	noted, ok := r.Context().Value(core.RefusalScopeKey{}).(*core.RefusalScope)
	if !ok || !noted.Known {
		return nil, false
	}
	ctx, cancel := s.Clock().WithTimeout(context.WithoutCancel(r.Context()), core.KeyedBookkeeping)
	defer cancel()
	steps, err := s.durableInvocationSteps(ctx, core.RequestKeyLogin(noted.Caller.Actor, noted.Caller.Human), input, noted.Generation)
	if err != nil {
		slog.ErrorContext(ctx, "dispatch: read durable invocation steps for a refusal", apirefusal.LogFields(err)...)
		return nil, false
	}
	if excludeKey != "" {
		steps = slices.DeleteFunc(steps, func(step invocations.Step) bool { return step.Key == excludeKey })
	}
	encoded, err := json.Marshal(steps)
	if err != nil {
		return nil, false
	}
	closing := bytes.LastIndexByte(body, '}')
	opening := `,"` + member + `":`
	if len(members) == 0 {
		opening = `"` + member + `":`
	}
	return slices.Concat(body[:closing], []byte(opening), encoded, body[closing:]), true
}
