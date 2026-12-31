package core

import (
	"bytes"
	"context"

	"io"
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func AgentsToAskFor(viewer model.Viewer, agents []contracts.DispatchWorkflowActor) []string {
	var asked []string
	for _, agent := range agents {
		if agent.ID != "" && !isCaller(viewer, agent) && !namesHiddenProject(viewer, agent) {
			asked = append(asked, agent.ID)
		}
	}
	slices.Sort(asked)
	return slices.Compact(asked)
}

func AgentsHiddenFrom(viewer model.Viewer, seen map[string]bool) func(contracts.DispatchWorkflowActor) bool {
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

func (s *Server) SeenSessionTitles(ctx context.Context, q Queryer, ids []string) (map[string]string, error) {
	if viewer, held := ViewerFrom(ctx); held {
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
type OriginWriter struct {
	http.ResponseWriter
	Ctx     context.Context `json:"-" dispatch:"private"`
	Stored  bool            `json:"-" dispatch:"private"`
	ByBlock bool            `json:"-" dispatch:"private"`
	passes  bool
	Status  int           `json:"-" dispatch:"private"`
	Held    *bytes.Buffer `json:"-" dispatch:"private"`
}

func (w *OriginWriter) decide(status int) {
	if w.Status != 0 {
		return
	}
	w.Status = status
	viewer, read := ViewerFrom(w.Ctx)
	switch {
	case read && access.SeesEveryRow(viewer), !CompressibleAnswer(w.Header()):
		return
	case (w.Stored || w.passes) && status == http.StatusOK, w.Header().Get("Content-Disposition") != "":
		return
	}
	w.Held = HoldAnswer()
}

func (w *OriginWriter) WriteHeader(status int) {
	if status >= http.StatusOK {
		w.decide(status)
	}
	if w.Held == nil {
		w.ResponseWriter.WriteHeader(status)
	}
}

func (w *OriginWriter) Write(body []byte) (int, error) {
	w.decide(http.StatusOK)
	if w.Held != nil {
		return w.Held.Write(body)
	}
	return w.ResponseWriter.Write(body)
}

func (w *OriginWriter) ReadFrom(body io.Reader) (int64, error) {
	w.decide(http.StatusOK)
	if w.Held != nil {
		return w.Held.ReadFrom(body)
	}
	if from, ok := w.ResponseWriter.(io.ReaderFrom); ok {
		return from.ReadFrom(body)
	}
	return io.Copy(WriteOnly{Writer: w.ResponseWriter}, body)
}

func (w *OriginWriter) FlushError() error {
	w.decide(http.StatusOK)
	if w.Held != nil {
		return nil
	}
	return http.NewResponseController(w.ResponseWriter).Flush()
}

func (w *OriginWriter) Flush() {
	_ = w.FlushError()
}

func (w *OriginWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
