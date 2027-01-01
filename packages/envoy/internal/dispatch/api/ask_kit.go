package api

import (
	"context"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/documents"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
	"github.com/sjawhar/envoy/internal/dispatch/usecases/asking"
)

func (s *server) askRoutes() *askroutes.Routes {
	return &askroutes.Routes{Kit: askKit{AskKit: core.AskKit{Server: s.Server}, server: s}, Asks: s.AskUses(), Clock: s.Clock()}
}

func askRoute(answer func(h *askroutes.Routes, w http.ResponseWriter, r *http.Request)) func(*core.Server, http.ResponseWriter, *http.Request) {
	return func(s *core.Server, w http.ResponseWriter, r *http.Request) {
		answer((&server{Server: s}).askRoutes(), w, r)
	}
}

type askKit struct {
	core.AskKit
	server *server
}

func (k askKit) ReserveRewrite() (*duty.Reservation, error) {
	worker, admitted := k.Detached.Reserve()
	if !admitted {
		return nil, core.ErrShuttingDown
	}
	return worker, nil
}

func (k askKit) RunRewrite(ctx context.Context, worker *duty.Reservation, person model.Actor, route string, requested asking.RunRequested, with reviewer.Model) {
	if run := requested.Run; run != nil {
		k.Publish(ctx, requested.Events...)
		core.PartialWriteRecipients(ctx)
		started := askRewriteRun{Run: *run, model: with}
		if asked := run.Waiting; asked != nil {
			started.waiting = &waitingSideQuestion{message: asked.Message, question: asked.Question, deadline: asked.Until}
		}
		worker.Go(func() { k.server.runAskRewrite(k.PostContext(), started) })
	}
	k.server.recordRewriteRequest(person, requested.Project, route)
}

func (k askKit) ViewerNow(r *http.Request) (now model.Viewer, refusal, err error) {
	return (&apiaccess.Server{Server: k.Server}).ViewerNow(r)
}

func (k askKit) MayOpen(r *http.Request, input askroutes.CreateAskInput) error {
	caller, err := k.server.callerOf(r)
	if err != nil {
		return err
	}
	_, err = k.JudgeNewAsk(r.Context(), k.Database(), caller, r, input, true)
	return err
}

func (s *server) openIssueAsk(w http.ResponseWriter, r *http.Request) {
	s.askRoutes().Create(w, r, s.askIssue(r))
}

func (s *server) openDocumentAsk(w http.ResponseWriter, r *http.Request) {
	if owner, ok := s.DocumentOwnerForHandler(w, r, core.RefusesDeleted); ok {
		s.askRoutes().Create(w, r, s.AskOwner(owner))
	}
}

func (s *server) listDocumentAsks(w http.ResponseWriter, r *http.Request) {
	if _, _, ok := s.AdmittedCaller(w, r); !ok {
		return
	}
	first := &pgx.Batch{}
	id, err := documents.QueueDocumentAskOwner(first, r)
	if err == nil {
		err = s.Deps.Store.Pool.SendBatchInOneTrip(r.Context(), first).Close()
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.askRoutes().ListOfOwner(w, r, s.AskOwner(core.DocumentOwner(id)))
}

func createAskQuery(r *http.Request) askroutes.CreateAskQuery {
	query := core.V2Query[askroutes.CreateAskQuery](r)
	if query.DryRun {
		accesslog.NoteDryRun(r.Context())
	}
	return query
}

func (s *server) openIssueAskV2(w http.ResponseWriter, r *http.Request) {
	query := createAskQuery(r)
	if s.RequireIssueV2(w, r, r.PathValue("key")) {
		s.askRoutes().CreateV2(w, r, s.askIssue(r), core.V2Body[askroutes.CreateAskInput](r), query)
	}
}

func (s *server) openDocumentAskV2(w http.ResponseWriter, r *http.Request) {
	query := createAskQuery(r)
	if owner, ok := s.DocumentOwnerForHandler(w, r, core.RefusesDeleted); ok {
		s.askRoutes().CreateV2(w, r, s.AskOwner(owner), core.V2Body[askroutes.CreateAskInput](r), query)
	}
}

func (s *server) replayIssueAsk(w http.ResponseWriter, r *http.Request, point core.AskRecovery, _ []byte) {
	if missing := s.askIssue(r).Missing; missing != nil {
		if err := missing(r.Context()); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	s.askRoutes().ReplayCreated(w, r, point.Opened(), core.ReplayedSuggestions())
}

func (s *server) replayDocumentAsk(w http.ResponseWriter, r *http.Request, point core.AskRecovery, _ []byte) {
	if _, ok := s.DocumentOwnerForHandler(w, r, core.ReadsDeleted); ok {
		s.askRoutes().ReplayCreated(w, r, point.Opened(), core.ReplayedSuggestions())
	}
}

func (s *server) replayIssueAskV2(w http.ResponseWriter, r *http.Request, point core.AskRecovery, _ []byte) {
	if s.RequireIssueV2(w, r, r.PathValue("key")) {
		s.askRoutes().ReplayCreatedV2(w, r, point.Opened(), core.ReplayedSuggestions())
	}
}

func (s *server) replayDocumentAskV2(w http.ResponseWriter, r *http.Request, point core.AskRecovery, _ []byte) {
	if _, ok := s.DocumentOwnerForHandler(w, r, core.ReadsDeleted); ok {
		s.askRoutes().ReplayCreatedV2(w, r, point.Opened(), core.ReplayedSuggestions())
	}
}

func (s *server) listIssueAsksV2(w http.ResponseWriter, r *http.Request) {
	owner := s.askIssue(r)
	owner.Held = func(b *pgx.Batch) error { return queueIssueHeldV2(r.Context(), b, r.PathValue("key")) }
	s.askRoutes().ListOfOwnerV2(w, r, owner, core.V2Query[askroutes.IssueAsksV2Query](r))
}

func (s *server) listDocumentAsksV2(w http.ResponseWriter, r *http.Request) {
	if _, _, ok := s.AdmittedCaller(w, r); !ok {
		return
	}
	id, err := core.ParseArtifactID(r.PathValue("id"))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	owner := s.AskOwner(core.DocumentOwner(id))
	owner.Held = func(b *pgx.Batch) error {
		_, err := documents.QueueDocumentAskOwner(b, r)
		return err
	}
	s.askRoutes().ListOfOwnerV2(w, r, owner, core.V2Query[askroutes.IssueAsksV2Query](r))
}

func (s *server) rewriteAskWithInstructions(w http.ResponseWriter, r *http.Request) {
	input, body := core.V2Body[askroutes.AskRewriteInput](r), core.V2BodyBytes(r)
	s.askRoutes().RewriteWithInstructions(w, r, input, body, core.UndeclaredMembers(&input, body))
}

func (s *server) askIssue(r *http.Request) askroutes.Owner {
	return s.AskOwner(core.IssueOwner(r.PathValue("key")))
}
