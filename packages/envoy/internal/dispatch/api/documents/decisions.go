package documents

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type keepDecisionInput struct {
	TextSHA256 string `json:"text_sha256" required:"true"`
}

func (s *Server) putDecisionStateV2(w http.ResponseWriter, r *http.Request) {
	if !core.DecodedWriteSchema(r) {
		s.UnderDecodedWriteSchema(w, r, s.putDecisionStateV2)
		return
	}
	actor, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	issuekit.Of(s.Server).KeepDecisionV2(w, r, actor, func() (model.Artifact, displaymodel.Decision, bool, error) {
		document, err := documentkit.LoadLiveArtifactRowByID(r.Context(), s.Deps.Store.Pool, r.PathValue("id"))
		if err != nil {
			return model.Artifact{}, displaymodel.Decision{}, false, err
		}
		decision, onNode, err := issuekit.Of(s.Server).KeptDecision(r.Context(), actor, document, r.PathValue("block_id"))
		return document, decision, onNode, err
	})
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
	if !core.DecodedWriteSchema(r) {
		s.UnderDecodedWriteSchema(w, r, func(w http.ResponseWriter, r *http.Request) {
			s.keepDecisionFrom(w, r, actor, input)
		})
		return
	}
	s.keepDecisionFrom(w, r, actor, input)
}

func (s *Server) keepDecisionFrom(w http.ResponseWriter, r *http.Request, actor model.Actor, input keepDecisionInput) {
	document, err := documentkit.Of(s.Server).LoadArtifactForRequest(r.Context(), s.Deps.Store.Pool, r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	blockID := r.PathValue("block_id")
	decision, onNode, err := issuekit.Of(s.Server).KeptDecision(r.Context(), actor, document, blockID)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if decision.TextSHA256 != input.TextSHA256 {
		core.WriteError(w, r, apicode.DecisionChanged,
			"the decision changed since it was read; read it again and keep what it says now")
		return
	}
	keep, err := issuekit.Of(s.Server).WriteDecisionKeep(r.Context(), actor, document, decision, onNode, nil)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, keep)
}
