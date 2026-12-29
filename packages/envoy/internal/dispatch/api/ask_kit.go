package api

import (
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
)

func (s *server) openIssueAsk(w http.ResponseWriter, r *http.Request) {
	s.AskRoutes().Create(w, r, s.askIssue(r))
}

func (s *server) openDocumentAsk(w http.ResponseWriter, r *http.Request) {
	if owner, ok := s.documentOwnerForHandler(w, r, core.RefusesDeleted); ok {
		s.AskRoutes().Create(w, r, s.AskOwner(owner))
	}
}

func (s *server) listDocumentAsks(w http.ResponseWriter, r *http.Request) {
	if _, _, ok := s.AdmittedCaller(w, r); !ok {
		return
	}
	first := &pgx.Batch{}
	id, err := queueDocumentAskOwner(first, r)
	if err == nil {
		err = s.Deps.Store.Pool.SendBatchInOneTrip(r.Context(), first).Close()
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.AskRoutes().ListOfOwner(w, r, s.AskOwner(core.DocumentOwner(id)))
}

func (s *server) openIssueAskV2(w http.ResponseWriter, r *http.Request) {
	if s.RequireIssueV2(w, r, r.PathValue("key")) {
		s.AskRoutes().CreateV2(w, r, s.askIssue(r), core.V2Body[askroutes.CreateAskInput](r))
	}
}

func (s *server) openDocumentAskV2(w http.ResponseWriter, r *http.Request) {
	if owner, ok := s.documentOwnerForHandler(w, r, core.RefusesDeleted); ok {
		s.AskRoutes().CreateV2(w, r, s.AskOwner(owner), core.V2Body[askroutes.CreateAskInput](r))
	}
}

func (s *server) listIssueAsksV2(w http.ResponseWriter, r *http.Request) {
	owner := s.askIssue(r)
	owner.Held = func(b *pgx.Batch) error { return queueIssueHeldV2(r.Context(), b, r.PathValue("key")) }
	s.AskRoutes().ListOfOwnerV2(w, r, owner, core.V2Query[askroutes.IssueAsksV2Query](r))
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
		_, err := queueDocumentAskOwner(b, r)
		return err
	}
	s.AskRoutes().ListOfOwnerV2(w, r, owner, core.V2Query[askroutes.IssueAsksV2Query](r))
}

func (s *server) rewriteAskWithInstructions(w http.ResponseWriter, r *http.Request) {
	input, body := core.V2Body[askroutes.AskRewriteInput](r), core.V2BodyBytes(r)
	s.AskRoutes().RewriteWithInstructions(w, r, input, body, core.UndeclaredMembers(&input, body))
}

func (s *server) askIssue(r *http.Request) askroutes.Owner {
	return s.AskOwner(core.IssueOwner(r.PathValue("key")))
}
