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
)

func (s *server) addInvocationStepsToRefusals(route apiRoute, handler http.HandlerFunc) http.HandlerFunc {
	if route.Version != apiV2 || !keyedMethod(route) {
		return handler
	}
	return func(w http.ResponseWriter, r *http.Request) {
		if input, err := parseInvocation(r); err != nil || input == nil {
			handler(w, r)
			return
		}
		answer := &invocationRefusalWriter{ResponseWriter: w}
		r = r.WithContext(context.WithValue(r.Context(), refusalCallerKey{}, new(refusalCaller)))
		handler(answer, r)
		if answer.holding {
			if body, added := s.withInvocationRefusalSteps(r, answer.body, ""); added {
				answer.body = body
				answer.Header().Set("Content-Length", strconv.Itoa(len(body)))
			}
			_ = answer.release()
		}
	}
}

type refusalCallerKey struct{}

// refusalCaller holds the caller that a gate behind addInvocationStepsToRefusals resolved, so the
// refusal's steps are read for that caller and its credential is not verified a second time. The
// first caller stays: a handler that sends a write of its own through another route's gate shares
// this request's context, and the refusal is of the outer request.
type refusalCaller struct {
	caller resolvedCaller
	known  bool
}

func noteRefusalCaller(ctx context.Context, caller resolvedCaller) {
	if noted, ok := ctx.Value(refusalCallerKey{}).(*refusalCaller); ok && !noted.known && caller.err == nil {
		noted.caller, noted.known = caller, true
	}
}

func noteLimitedCaller(r *http.Request) {
	if caller, ok := r.Context().Value(resolvedCallerKey{}).(resolvedCaller); ok {
		noteRefusalCaller(r.Context(), caller)
	}
}

type invocationRefusalWriter struct {
	http.ResponseWriter
	status  int
	body    []byte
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
	w.holding = status >= http.StatusBadRequest && status < 600 && invocationRefusalJSON(w.Header())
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
	if len(body) >= keyedAnswerKept-len(w.body) {
		if err := w.release(); err != nil {
			return 0, err
		}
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

func (s *server) enrichInvocationRefusal(r *http.Request, answer *keyedAnswer) {
	if answer.passed || answer.finalStatus() < http.StatusBadRequest || answer.finalStatus() >= 600 ||
		!invocationRefusalJSON(answer.Header()) {
		return
	}
	excludeKey := ""
	if key, present, err := requestKeyHeader(r); present && err == nil {
		excludeKey = key.logical
	}
	if body, added := s.withInvocationRefusalSteps(r, answer.body.Bytes(), excludeKey); added {
		answer.body = *bytes.NewBuffer(body)
		answer.Header().Set("Content-Length", strconv.Itoa(len(body)))
	}
}

func invocationRefusalJSON(header http.Header) bool {
	if header.Get("Content-Encoding") != "" {
		return false
	}
	mediaType, _, err := mime.ParseMediaType(header.Get("Content-Type"))
	return err == nil && (mediaType == "application/json" || strings.HasSuffix(mediaType, "+json"))
}

func (s *server) withInvocationRefusalSteps(r *http.Request, body []byte, excludeKey string) ([]byte, bool) {
	if len(body) >= keyedAnswerKept || s.deps.Store == nil || s.deps.Store.Pool == nil {
		return nil, false
	}
	var members map[string]json.RawMessage
	if json.Unmarshal(body, &members) != nil || members == nil {
		return nil, false
	}
	if _, exists := members["steps"]; exists {
		return nil, false
	}
	input, err := parseInvocation(r)
	if err != nil || input == nil {
		return nil, false
	}
	noted, ok := r.Context().Value(refusalCallerKey{}).(*refusalCaller)
	if !ok || !noted.known {
		return nil, false
	}
	ctx, cancel := s.clock().WithTimeout(context.WithoutCancel(r.Context()), keyedBookkeeping)
	defer cancel()
	steps, err := s.durableInvocationSteps(ctx, requestKeyLogin(noted.caller.actor, noted.caller.human), input)
	if err != nil {
		slog.ErrorContext(ctx, "dispatch: read durable invocation steps for a refusal", "error", err)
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
	member := `,"steps":`
	if len(members) == 0 {
		member = `"steps":`
	}
	return slices.Concat(body[:closing], []byte(member), encoded, body[closing:]), true
}
