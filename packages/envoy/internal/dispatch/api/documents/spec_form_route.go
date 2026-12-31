package documents

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/specform"
)

type specFormQuery struct {
	Version int `query:"version"`
}

func (s *Server) getArtifactSpecForm(w http.ResponseWriter, r *http.Request) {
	pool := s.Deps.Store.Pool
	artifact, err := documentkit.Of(s.Server).LoadArtifactForRequest(r.Context(), pool, r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if artifact.Kind != "doc" {
		core.WriteError(w, r, apicode.NotDocument, "only a document holds texts of The Spec")
		return
	}
	version, present, valid := apiform.QueryInt(r.URL.Query(), "version", 1, maxApprovalVersion)
	if present && !valid {
		core.WriteError(w, r, apicode.InvalidQuery, "version must be a whole number of 1 or more")
		return
	}
	if !present {
		if version, err = documentkit.SettledVersionNumber(r.Context(), pool, artifact.ID); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if version == 0 {
			core.WriteError(w, r, apicode.NoVersion, "the document has no settled version to read yet")
			return
		}
	}
	result, err := s.Deps.SpecForm.SpecFormOf(r.Context(), pool, conversationkit.TermsUnheld(), []model.AskApprovalDocument{{ArtifactID: artifact.ID, Name: artifact.Name, Version: version}}, core.ActRead)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	document := result.Documents[0]
	plays := ""
	switch {
	case core.IsSpecDocument(artifact):
		plays = "spec"
	case core.DocumentPlays(artifact, model.ArtifactRoleVerification):
		plays = model.ArtifactRoleVerification
	}
	root, held, list, err := core.SpecFormAnswerFor(r.Context(), pool, artifact.ID, document.Root, document.Findings, document.List)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	findings := held[:min(len(held), core.SpecFormFindingsHeld)]
	refuses := document.InScope() && len(held) > 0
	core.WriteJSON(w, http.StatusOK, specFormRead{
		ArtifactID:      artifact.ID,
		Name:            artifact.Name,
		Version:         version,
		InScope:         document.InScope(),
		Scope:           document.Scope,
		Plays:           plays,
		Root:            root,
		Texts:           document.Texts,
		Findings:        findings,
		FindingsTotal:   len(held),
		FindingLines:    specform.Listing(artifact.Name, version, refuses, core.PlainFindings(findings), len(held)),
		SpecFormList:    list,
		RefusesApproval: refuses,
	})
}
