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
	"github.com/sjawhar/envoy/internal/dispatch/platform/refusalform"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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
	Member  string `json:"-" dispatch:"private"`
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
	if status >= http.StatusBadRequest && status < 600 {
		w.Member, w.Holding = InvocationStepsMember(w.Header())
	}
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

func InvocationStepsMember(header http.Header) (member string, holds bool) {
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

func (s *Server) WithInvocationRefusalSteps(r *http.Request, member string, body []byte, excludeKey string) ([]byte, bool) {
	if s.Deps.Store == nil || s.Deps.Store.Pool == nil {
		return nil, false
	}
	ctx, cancel := s.Clock().WithTimeout(context.WithoutCancel(r.Context()), core.KeyedBookkeeping)
	defer cancel()
	named, added, err := s.withStepsReadIn(ctx, s.Deps.Store.Pool, r, member, body, excludeKey)
	if err != nil {
		slog.ErrorContext(ctx, "dispatch: read durable invocation steps for a refusal", apirefusal.LogFields(err)...)
		return nil, false
	}
	return named, added
}

func (s *Server) withStepsReadIn(
	ctx context.Context, q store.Queryer, r *http.Request, member string, body []byte, excludeKey string,
) (named []byte, added bool, err error) {
	if !lacksMember(body, member) {
		return nil, false, nil
	}
	input, err := ParseInvocation(r)
	if err != nil || input == nil {
		return nil, false, nil
	}
	noted, ok := r.Context().Value(core.RefusalScopeKey{}).(*core.RefusalScope)
	if !ok || !noted.Known {
		return nil, false, nil
	}
	steps, err := s.durableInvocationSteps(ctx, q, core.RequestKeyLogin(noted.Caller.Actor, noted.Caller.Human), input, noted.Generation)
	if err != nil {
		return nil, false, err
	}
	if excludeKey != "" {
		steps = slices.DeleteFunc(steps, func(step invocations.Step) bool { return step.Key == excludeKey })
	}
	encoded, err := json.Marshal(steps)
	if err != nil {
		return nil, false, err
	}
	return withLastMember(body, member, encoded), true, nil
}

func lacksMember(body []byte, member string) bool {
	var members map[string]json.RawMessage
	if json.Unmarshal(body, &members) != nil || members == nil {
		return false
	}
	_, exists := members[member]
	return !exists
}

func withLastMember(body []byte, member string, value json.RawMessage) []byte {
	closing := bytes.LastIndexByte(body, '}')
	opening := `"` + member + `":`
	if !bytes.HasSuffix(bytes.TrimSpace(body[:closing]), []byte("{")) {
		opening = "," + opening
	}
	return slices.Concat(body[:closing], []byte(opening), value, body[closing:])
}

// RefusalStepsMember is the member in which answer names the steps of its invocation, where it is a refusal that can.
func RefusalStepsMember(answer *core.KeyedAnswer) (member string, holds bool) {
	if answer.Passed || answer.FinalStatus() < http.StatusBadRequest || answer.FinalStatus() >= 600 {
		return "", false
	}
	return InvocationStepsMember(answer.Header())
}

// TakeStoredSteps gives the refusal live the steps that the commit of its write stored with it, so that its caller and a
// repeat read the same ones.
func TakeStoredSteps(live, stored *core.KeyedAnswer) {
	member, holds := RefusalStepsMember(stored)
	start, end, named := core.TopLevelMember(stored.Body.Bytes(), member)
	if ofLive, holdsLive := RefusalStepsMember(live); holds && named && holdsLive && ofLive == member && lacksMember(live.Body.Bytes(), member) {
		live.ReplaceBody(withLastMember(live.Body.Bytes(), member, stored.Body.Bytes()[start:end]))
	}
}

// InvocationStepKey is the key under which the invocation of r knows its step, "" where r has none.
func InvocationStepKey(r *http.Request) string {
	key, present, err := core.RequestKeyHeader(r)
	if !present || err != nil {
		return ""
	}
	return key.Logical
}
