package api

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"slices"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (s *server) hideAgentOrigins(route core.ApiRoute, next http.HandlerFunc) http.HandlerFunc {
	stored, deliveries := answersStored(route), answersDeliveries(route)
	tagsCut := route.Method == http.MethodGet && (deliveries || route.Shape.Opaque == "" && answersAny(route, reflect.TypeFor[model.Actor]()))
	return func(w http.ResponseWriter, r *http.Request) {
		caller, _, admitted := core.AdmittedCallerOf(r)
		if !admitted {
			next(w, r)
			return
		}
		r = core.RequestWithViewer(r, caller)
		r = r.WithContext(access.WithReaders(r.Context()))
		answer := &originWriter{ResponseWriter: w, ctx: r.Context(), stored: stored, deliveries: deliveries}
		asked := r
		if tagsCut {
			asked = s.askedByNoTag(r)
		}
		next(answer, asked)
		if answer.held != nil {
			s.writeWithoutHiddenAgents(answer, r, tagsCut)
			requestkit.ReleaseAnswer(answer.held)
		}
	}
}

func answersStored(route core.ApiRoute) bool {
	return route.Shape.Opaque != "" && route.Shape.Response == nil
}

func (s *server) writeWithoutHiddenAgents(answer *originWriter, r *http.Request, tagsCut bool) {
	ctx, header := r.Context(), answer.Header()
	body, err := s.withoutHiddenOrigins(ctx, header, answer.held.Bytes())
	if err == nil && answer.deliveries {
		body, err = s.withoutHiddenDeliveries(ctx, header, body)
	}
	if err != nil {
		header.Del("Content-Length")
		header.Del("ETag")
		s.WriteHandlerError(answer.ResponseWriter, r, fmt.Errorf("read the agents that the answer names: %w", err))
		return
	}
	if tagsCut && answer.status == http.StatusOK && s.answeredByTagOfCut(answer.ResponseWriter, r, body) {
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
	if len(placed) == 0 && !agents.NameDaemon() {
		return body, nil
	}
	readers, unread := s.hidingReaders(ctx)
	if len(readers) == 0 {
		return body, nil
	}
	failed := []error{unread}
	hides := make([]func(contracts.DispatchWorkflowActor) bool, len(readers))
	for index, reader := range readers {
		hidden, unasked := s.HiddenAgents(ctx, reader, placed)
		hides[index], failed = hidden, append(failed, unasked)
	}
	if err := errors.Join(failed...); err != nil {
		s.WarnOriginsUnread(ctx, err)
		header.Del("ETag")
	}
	header.Del("Content-Length")
	return agents.HideOrigins(func(agent contracts.DispatchWorkflowActor) bool {
		return slices.ContainsFunc(hides, func(hidden func(contracts.DispatchWorkflowActor) bool) bool { return hidden(agent) })
	}, func(project string) bool {
		return !slices.ContainsFunc(readers, func(reader model.Viewer) bool { return !core.NamesDaemonTo(reader)(project) })
	}), nil
}

func (s *server) hidingReaders(ctx context.Context) ([]model.Viewer, error) {
	gate, err := s.RequestViewer(ctx)
	var hiding []model.Viewer
	held := map[string]bool{}
	for _, reader := range append([]model.Viewer{gate}, access.KeptReaders(ctx)...) {
		if access.SeesEveryRow(reader) {
			continue
		}
		if sight := string(access.VisibilityArgument(reader)); !held[sight] {
			held[sight] = true
			hiding = append(hiding, reader)
		}
	}
	return hiding, err
}

type originWriter struct {
	http.ResponseWriter
	ctx        context.Context
	stored     bool
	deliveries bool
	passes     bool
	status     int
	held       *bytes.Buffer
}

func (w *originWriter) decide(status int) {
	if w.status != 0 {
		return
	}
	w.status = status
	gate, read := core.ViewerFrom(w.ctx)
	hides := func(reader model.Viewer) bool { return !access.SeesEveryRow(reader) }
	switch {
	case read && !hides(gate) && !slices.ContainsFunc(access.KeptReaders(w.ctx), hides), !requestkit.CompressibleAnswer(w.Header()):
		return
	case (w.stored || w.passes) && status == http.StatusOK, w.Header().Get("Content-Disposition") != "":
		return
	}
	w.held = requestkit.HoldAnswer()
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

func (w *originWriter) PassBlocks() { w.passes = true }

func (w *originWriter) AnswerAs(row core.ApiRoute) {
	w.stored, w.deliveries = answersStored(row), answersDeliveries(row)
}

func (w *originWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
