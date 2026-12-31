package requestkit

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"mime"
	"net/http"
	"slices"

	"strings"

	"github.com/sjawhar/envoy/dispatchwire/invocations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
)

func noteRefusalGeneration(ctx context.Context, generation string) {
	if noted, ok := ctx.Value(core.RefusalScopeKey{}).(*core.RefusalScope); ok {
		noted.Generation = generation
	}
}

type InvocationRefusalWriter struct {
	http.ResponseWriter
	status  int
	Body    []byte `json:"-" dispatch:"private"`
	Holding bool   `json:"-" dispatch:"private"`
}

func (w *InvocationRefusalWriter) WriteHeader(status int) {
	if w.status != 0 {
		return
	}
	if status >= 100 && status < http.StatusOK && status != http.StatusSwitchingProtocols {
		w.ResponseWriter.WriteHeader(status)
		return
	}
	w.status = status
	w.Holding = status >= http.StatusBadRequest && status < 600 && InvocationRefusalJSON(w.Header())
	if !w.Holding {
		w.ResponseWriter.WriteHeader(status)
	}
}

func (w *InvocationRefusalWriter) Write(body []byte) (int, error) {
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	if !w.Holding {
		return w.ResponseWriter.Write(body)
	}
	w.Body = append(w.Body, body...)
	return len(body), nil
}

func (w *InvocationRefusalWriter) Release() error {
	w.Holding = false
	w.ResponseWriter.WriteHeader(w.status)
	if len(w.Body) == 0 {
		return nil
	}
	_, err := w.ResponseWriter.Write(w.Body)
	w.Body = nil
	return err
}

func (w *InvocationRefusalWriter) FlushError() error {
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	if w.Holding {
		if err := w.Release(); err != nil {
			return err
		}
	}
	return http.NewResponseController(w.ResponseWriter).Flush()
}

func (w *InvocationRefusalWriter) Flush() { _ = w.FlushError() }

func (w *InvocationRefusalWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func InvocationRefusalJSON(header http.Header) bool {
	if header.Get("Content-Encoding") != "" {
		return false
	}
	mediaType, _, err := mime.ParseMediaType(header.Get("Content-Type"))
	return err == nil && (mediaType == "application/json" || strings.HasSuffix(mediaType, "+json"))
}

func InvocationStepsMember(header http.Header) string {
	if apirefusal.IsProblem(header) {
		return apirefusal.InvocationStepsMember(apirefusal.V2Problem)
	}
	return apirefusal.InvocationStepsMember(apirefusal.V2)
}

func (s *Server) WithInvocationRefusalSteps(r *http.Request, member string, body []byte, excludeKey string) ([]byte, bool) {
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
	input, err := ParseInvocation(r)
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
	opening := `,"` + member + `":`
	if len(members) == 0 {
		opening = `"` + member + `":`
	}
	return slices.Concat(body[:closing], []byte(opening), encoded, body[closing:]), true
}
