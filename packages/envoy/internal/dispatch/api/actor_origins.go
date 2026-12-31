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
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (s *server) hideAgentOrigins(_ core.ApiRoute, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		caller, _, admitted := core.AdmittedCallerOf(r)
		if !admitted {
			next(w, r)
			return
		}
		r = core.RequestWithViewer(r, caller)
		answer := &originWriter{ResponseWriter: w, ctx: r.Context()}
		next(answer, r)
		if answer.held != nil {
			s.writeWithoutHiddenOrigins(answer, r)
			releaseAnswer(answer.held)
		}
	}
}

func (s *server) writeWithoutHiddenOrigins(answer *originWriter, r *http.Request) {
	ctx, header, body := r.Context(), answer.Header(), answer.held.Bytes()
	agents, err := contracts.FindDispatchAgents(body)
	if err != nil {
		header.Del("Content-Length")
		header.Del("ETag")
		s.WriteHandlerError(answer.ResponseWriter, r, fmt.Errorf("read the agents that the answer names: %w", err))
		return
	}
	if placed := agents.Placed(); len(placed) > 0 {
		_, err := s.RequestViewer(ctx)
		if viewer, _ := core.ViewerFrom(ctx); !access.SeesEveryRow(viewer) {
			hides, unasked := s.hiddenAgents(ctx, viewer, placed)
			if err := errors.Join(err, unasked); err != nil {
				s.Log().WarnContext(ctx, "dispatch: an answer leaves without the origins of agents, since it could not be read which of them its caller sees",
					append([]any{"operation", core.RouteName(ctx)}, apirefusal.LogFields(err)...)...)
				header.Del("ETag")
			}
			body, _ = agents.HideOrigins(hides)
			header.Del("Content-Length")
		}
	}
	answer.ResponseWriter.WriteHeader(answer.status)
	if len(body) > 0 {
		_, _ = answer.ResponseWriter.Write(body)
	}
}

// hiddenAgents tells which of agents viewer does not see: by the projects that an agent names
// itself, and by one question for all the others. Where the question fails, it hides each of those
// and answers the failure too.
func (s *server) hiddenAgents(ctx context.Context, viewer model.Viewer, agents []contracts.DispatchWorkflowActor) (func(contracts.DispatchWorkflowActor) bool, error) {
	own := func(agent contracts.DispatchWorkflowActor) bool { return agent.ID != "" && agent.ID == viewer.Session }
	var asked []string
	for _, agent := range agents {
		if agent.ID != "" && !own(agent) && len(agent.Projects()) == 0 {
			asked = append(asked, agent.ID)
		}
	}
	slices.Sort(asked)
	seen, err := projectVisibleSessions(ctx, s.Database(), slices.Compact(asked), viewer)
	return func(agent contracts.DispatchWorkflowActor) bool {
		projects := agent.Projects()
		switch {
		case own(agent):
			return false
		case len(projects) == 0:
			return !seen[agent.ID]
		}
		return slices.ContainsFunc(projects, func(project string) bool { return !viewer.Reads(project) })
	}, err
}

type originWriter struct {
	http.ResponseWriter
	ctx    context.Context
	status int
	held   *bytes.Buffer
}

func (w *originWriter) decide(status int) {
	if w.status != 0 {
		return
	}
	w.status = status
	viewer, read := core.ViewerFrom(w.ctx)
	if read && access.SeesEveryRow(viewer) || !compressibleAnswer(w.Header()) || w.Header().Get("Content-Disposition") != "" {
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
