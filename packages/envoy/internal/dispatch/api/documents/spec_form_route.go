package documents

import (
	"context"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/specform"
)

type specFormQuery struct {
	Version int `query:"version"`
}

func (s *Server) getArtifactSpecForm(w http.ResponseWriter, r *http.Request) {
	artifact, err := s.specFormDocument(r.Context(), r.PathValue("id"), apicode.NotDocument)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	version, present, valid := apiform.QueryInt(r.URL.Query(), "version", 1, maxApprovalVersion)
	if present && !valid {
		core.WriteError(w, r, apicode.InvalidQuery, "version must be a whole number of 1 or more")
		return
	}
	answer, err := s.readSpecForm(r.Context(), artifact, version)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, answer)
}

func (s *Server) specFormDocument(ctx context.Context, id string, file apicode.Code) (model.Artifact, error) {
	artifact, err := documentkit.LoadLiveArtifactRowByID(ctx, s.StoreOf(ctx).Pool, id)
	if err != nil {
		return model.Artifact{}, err
	}
	if artifact.Kind != "doc" {
		return model.Artifact{}, apicode.Refuse(file, "only a document holds texts of The Spec")
	}
	return artifact, nil
}

// readSpecForm reads the form in version of artifact, and in its latest settled version where version is 0.
func (s *Server) readSpecForm(ctx context.Context, artifact model.Artifact, version int) (displaymodel.SpecFormRead, error) {
	var none displaymodel.SpecFormRead
	pool := s.StoreOf(ctx).Pool
	if version == 0 {
		settled, err := documentkit.SettledVersionNumber(ctx, pool, artifact.ID)
		if err != nil {
			return none, err
		}
		if settled == 0 {
			return none, apicode.Refuse(apicode.NoVersion, "the document has no settled version to read yet")
		}
		version = settled
	}
	result, err := s.Deps.SpecForm.SpecFormOf(ctx, pool, conversationkit.TermsUnheld(), []model.AskApprovalDocument{{ArtifactID: artifact.ID, Name: artifact.Name, Version: version}}, core.ActRead)
	if err != nil {
		return none, err
	}
	document := result.Documents[0]
	plays := ""
	switch {
	case core.IsSpecDocument(artifact):
		plays = "spec"
	case core.DocumentPlays(artifact, model.ArtifactRoleVerification):
		plays = model.ArtifactRoleVerification
	}
	root, held, list, err := core.SpecFormAnswerFor(ctx, pool, artifact.ID, document.Root, document.Findings, document.List)
	if err != nil {
		return none, err
	}
	findings := held[:min(len(held), core.SpecFormFindingsHeld)]
	refuses := document.InScope() && len(held) > 0
	return displaymodel.SpecFormRead{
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
	}, nil
}
