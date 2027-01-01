package documents

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/documentkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues/issuekit"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

type keepDecisionInput struct {
	TextSHA256 string `json:"text_sha256" required:"true"`
}

func (s *Server) keepDecision(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	var input keepDecisionInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if input.TextSHA256 == "" {
		core.WriteError(w, r, apicode.InvalidKeep,
			"text_sha256 is the text_sha256 the decision was read at")
		return
	}
	if s.AnsweredUnderWriteSchema(w, r, func(w http.ResponseWriter, r *http.Request) {
		s.keepDecisionFrom(w, r, actor, input)
	}) {
		return
	}
	s.keepDecisionFrom(w, r, actor, input)
}

func (s *Server) keepDecisionFrom(w http.ResponseWriter, r *http.Request, actor model.Actor, input keepDecisionInput) {
	document, err := documentkit.Of(s.Server).LoadArtifactRowForRequest(r.Context(), s.Deps.Store.Pool, r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if document.IssueKey != nil {
		core.SuccessorValue(r, "key", *document.IssueKey)
	}
	blockID := r.PathValue("block_id")
	decision, err := issuekit.Of(s.Server).KeptDecision(r.Context(), actor, document, blockID)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if decision.TextSHA256 != input.TextSHA256 {
		core.WriteError(w, r, apicode.DecisionChanged,
			"the decision changed since it was read; read it again and keep what it says now")
		return
	}
	keep, err := issuekit.Of(s.Server).WriteDecisionKeep(r.Context(), actor, document, decision, nil)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, keep)
}
