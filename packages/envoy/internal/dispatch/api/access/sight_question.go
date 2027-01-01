package access

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type sightQuestionKey struct{}

type sightQuestion struct {
	route  core.ApiRoute
	named  string
	viewer *core.LazyViewer
	passed bool
}

// ReadsItsRowInSnapshot says that QueueSeen can ask the question that the route's gate asks.
func ReadsItsRowInSnapshot(route core.ApiRoute) bool {
	return core.SeesNow(route.ProjectOf) && (targetsAnAsk(route) && route.ProjectOf == core.ProjectPathAskForAPI || !(&Server{}).HeldByTheHiddenTargetCheck(route))
}

func sightQuestionOf(ctx context.Context) *sightQuestion {
	question, _ := ctx.Value(sightQuestionKey{}).(*sightQuestion)
	return question
}

func (q *sightQuestion) idsOf() *routing.IDRoute {
	if q == nil {
		return nil
	}
	return q.route.IDs
}

func (q *sightQuestion) answered(ctx context.Context, of core.ProjectPath, path core.PathValues, viewer model.Viewer, refusal error) {
	if q == nil {
		return
	}
	q.viewer.Fill(viewer)
	access.KeepReader(ctx, viewer)
	if refusal == nil && of == q.route.ProjectOf && core.SightName(of, path) == q.named {
		q.passed = true
	}
}

func (s *Server) leavesToSnapshot(route core.ApiRoute, ctx context.Context) bool {
	_, past := asof.CutFrom(ctx)
	return route.SightInSnapshot && !past && s.Deps.Store != nil && s.Deps.Store.Pool != nil
}

func (s *Server) askInSnapshot(route core.ApiRoute, next http.HandlerFunc, w http.ResponseWriter, r *http.Request) {
	caller, _, admitted := core.AdmittedCallerOf(r)
	if !admitted {
		s.WriteAuthenticationError(w, r, core.ErrNoAdmittedCaller)
		return
	}
	if _, err := access.CredentialArgument(caller); err != nil {
		s.WriteAuthenticationError(w, r, core.ViewerReadRefusal(err))
		return
	}
	ctx, left := core.LeaveViewerToSnapshot(r.Context(), caller)
	question := &sightQuestion{route: route, named: core.SightName(route.ProjectOf, r), viewer: left}
	answer := &sightAnswer{ResponseWriter: w, question: question, header: w.Header().Clone()}
	answer.refuse = func(fault error) {
		core.WriteError(w, r, apicode.InternalError, "internal server error")
		s.LogHandlerError(r, slog.LevelError, "dispatch: API handler failed", fault, "fault", fault.Error())
	}
	next(answer, r.WithContext(context.WithValue(ctx, sightQuestionKey{}, question)))
	if r.Context().Err() == nil {
		answer.begin(http.StatusOK)
	}
}

var (
	errSightUnasked = errors.New("its declaration states SightInSnapshot, and it answers without a yes of QueueSeen about the row of its path")
	errViewerEarly  = errors.New("its declaration states SightInSnapshot, and it asks the request for the viewer before the batch of QueueSeen has closed")
)

type sightAnswer struct {
	http.ResponseWriter
	question       *sightQuestion
	header         http.Header
	refuse         func(error)
	begun, refused bool
}

func (w *sightAnswer) fault(status int) error {
	fault := errSightUnasked
	switch {
	case w.question.viewer.AskedEarly():
		fault = errViewerEarly
	case status >= http.StatusBadRequest || w.question.passed:
		return nil
	}
	return fmt.Errorf("%s %s: %w", w.question.route.Method, w.question.route.Pattern, fault)
}

func (w *sightAnswer) begin(status int) bool {
	if w.begun {
		return !w.refused
	}
	w.begun = true
	fault := w.fault(status)
	w.question.viewer.Release()
	if fault != nil {
		w.refused = true
		clear(w.Header())
		maps.Copy(w.Header(), w.header)
		w.refuse(fault)
	}
	return !w.refused
}

func (w *sightAnswer) WriteHeader(status int) {
	if status < http.StatusOK && status != http.StatusSwitchingProtocols || w.begin(status) {
		w.ResponseWriter.WriteHeader(status)
	}
}

func (w *sightAnswer) Write(body []byte) (int, error) {
	if !w.begin(http.StatusOK) {
		return len(body), nil
	}
	return w.ResponseWriter.Write(body)
}

func (w *sightAnswer) FlushError() error {
	if !w.begin(http.StatusOK) {
		return nil
	}
	return http.NewResponseController(w.ResponseWriter).Flush()
}

func (w *sightAnswer) Flush() { _ = w.FlushError() }

func (w *sightAnswer) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	if fault := w.fault(http.StatusSwitchingProtocols); fault != nil {
		return nil, nil, fault
	}
	return http.NewResponseController(w.ResponseWriter).Hijack()
}

func (w *sightAnswer) Unwrap() http.ResponseWriter { return w.ResponseWriter }
