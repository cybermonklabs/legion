package api

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (s *server) hideAgentOrigins(route core.ApiRoute, next http.HandlerFunc) http.HandlerFunc {
	stored := route.Shape.Opaque != "" && route.Shape.Response == nil
	return func(w http.ResponseWriter, r *http.Request) {
		caller, _, admitted := core.AdmittedCallerOf(r)
		if !admitted {
			next(w, r)
			return
		}
		r = core.RequestWithViewer(r, caller)
		answer := &originWriter{ResponseWriter: w, ctx: r.Context(), stored: stored, byBlock: route.Read.HidesOriginsByBlock}
		next(answer, r)
		if answer.held != nil {
			s.writeWithoutHiddenOrigins(answer, r)
			releaseAnswer(answer.held)
		}
	}
}

func (s *server) writeWithoutHiddenOrigins(answer *originWriter, r *http.Request) {
	ctx, header := r.Context(), answer.Header()
	body, err := s.withoutHiddenOrigins(ctx, header, answer.held.Bytes())
	if err != nil {
		header.Del("Content-Length")
		header.Del("ETag")
		s.WriteHandlerError(answer.ResponseWriter, r, fmt.Errorf("read the agents that the answer names: %w", err))
		return
	}
	answer.ResponseWriter.WriteHeader(answer.status)
	if len(body) > 0 {
		_, _ = answer.ResponseWriter.Write(body)
	}
}

func (s *server) withoutHiddenOrigins(ctx context.Context, header http.Header, body []byte) ([]byte, error) {
	agents, err := contracts.FindDispatchAgents(body)
	if err != nil {
		return nil, err
	}
	placed := agents.Placed()
	if len(placed) == 0 {
		return body, nil
	}
	_, unread := s.RequestViewer(ctx)
	viewer, _ := core.ViewerFrom(ctx)
	if access.SeesEveryRow(viewer) {
		return body, nil
	}
	hides, unasked := s.hiddenAgents(ctx, viewer, placed)
	if err := errors.Join(unread, unasked); err != nil {
		s.warnOriginsUnread(ctx, err)
		header.Del("ETag")
	}
	header.Del("Content-Length")
	return agents.HideOrigins(hides), nil
}

func (s *server) warnOriginsUnread(ctx context.Context, err error) {
	s.Log().WarnContext(ctx, "dispatch: the origins of agents are left out, since it could not be read which of them the reader sees",
		append([]any{"operation", core.RouteName(ctx)}, apirefusal.LogFields(err)...)...)
}

// hiddenAgents tells which of agents viewer does not see: each that names a project hidden from
// viewer, and by one question for all the others each that the list of agents hides, since an agent
// can work in more projects than the one it names. Where the question fails, it hides all that it
// asked for and answers the failure too.
func (s *server) hiddenAgents(ctx context.Context, viewer model.Viewer, agents []contracts.DispatchWorkflowActor) (func(contracts.DispatchWorkflowActor) bool, error) {
	seen, err := s.ProjectVisibleSessions(ctx, s.Database(), agentsToAskFor(viewer, agents), viewer)
	return agentsHiddenFrom(viewer, seen), err
}

func agentsToAskFor(viewer model.Viewer, agents []contracts.DispatchWorkflowActor) []string {
	var asked []string
	for _, agent := range agents {
		if agent.ID != "" && !isCaller(viewer, agent) && !namesHiddenProject(viewer, agent) {
			asked = append(asked, agent.ID)
		}
	}
	slices.Sort(asked)
	return slices.Compact(asked)
}

func agentsHiddenFrom(viewer model.Viewer, seen map[string]bool) func(contracts.DispatchWorkflowActor) bool {
	return func(agent contracts.DispatchWorkflowActor) bool {
		return !isCaller(viewer, agent) && (namesHiddenProject(viewer, agent) || !seen[agent.ID])
	}
}

func isCaller(viewer model.Viewer, agent contracts.DispatchWorkflowActor) bool {
	return agent.ID != "" && agent.ID == viewer.Session
}

func namesHiddenProject(viewer model.Viewer, agent contracts.DispatchWorkflowActor) bool {
	return slices.ContainsFunc(agent.Projects(), func(project string) bool { return !viewer.Reads(project) })
}

func (s *server) seenSessionTitles(ctx context.Context, q core.Queryer, ids []string) (map[string]string, error) {
	if viewer, held := core.ViewerFrom(ctx); held {
		seen, err := s.ProjectVisibleSessions(ctx, q, ids, viewer)
		if err != nil {
			return nil, err
		}
		ids = slices.DeleteFunc(slices.Clone(ids), func(id string) bool { return !seen[id] })
	}
	return delivery.ResolveSessionTitles(ctx, q, ids)
}

// originWriter holds an answer that can name an agent the caller does not see. It passes the bytes
// of a file, which every route that serves one sends as an attachment, the answer of a route that
// declares nothing but stored bytes, and a list whose stream hides the origins in each block.
type originWriter struct {
	http.ResponseWriter
	ctx     context.Context
	stored  bool
	byBlock bool
	passes  bool
	status  int
	held    *bytes.Buffer
}

func (w *originWriter) decide(status int) {
	if w.status != 0 {
		return
	}
	w.status = status
	viewer, read := core.ViewerFrom(w.ctx)
	switch {
	case read && access.SeesEveryRow(viewer), !compressibleAnswer(w.Header()):
		return
	case (w.stored || w.passes) && status == http.StatusOK, w.Header().Get("Content-Disposition") != "":
		return
	}
	w.held = holdAnswer()
}

func (w *originWriter) WriteHeader(status int) {
	if status >= http.StatusOK {
		w.decide(status)
	}
	if w.held == nil {
		w.ResponseWriter.WriteHeader(status)
	}
}

func (w *originWriter) Write(body []byte) (int, error) {
	w.decide(http.StatusOK)
	if w.held != nil {
		return w.held.Write(body)
	}
	return w.ResponseWriter.Write(body)
}

func (w *originWriter) ReadFrom(body io.Reader) (int64, error) {
	w.decide(http.StatusOK)
	if w.held != nil {
		return w.held.ReadFrom(body)
	}
	if from, ok := w.ResponseWriter.(io.ReaderFrom); ok {
		return from.ReadFrom(body)
	}
	return io.Copy(core.WriteOnly{Writer: w.ResponseWriter}, body)
}

func (w *originWriter) FlushError() error {
	w.decide(http.StatusOK)
	if w.held != nil {
		return nil
	}
	return http.NewResponseController(w.ResponseWriter).Flush()
}

func (w *originWriter) Flush() {
	_ = w.FlushError()
}

func (w *originWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
