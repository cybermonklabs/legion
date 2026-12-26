package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPut, Pattern: "/artifacts/{id}/decisions/{block_id}/state", Auth: authAny, Versions: onlyV2,
		Sight: sightPath,
		Description: "Keep the decision at block_id of the named document, as the caller read it. " +
			"Requires the person and approve scopes. Send state kept and the decision's own text_sha256. " +
			"The same person keeping the same text reads the existing keep without writing. A different person " +
			"takes over the keep. 404 ARTIFACT_NOT_FOUND for a missing document, 410 ARTIFACT_DELETED for a " +
			"deleted document, and 404 BLOCK_NOT_FOUND for a block that holds no current decision. " +
			"409 DECISION_CHANGED if the text has changed, 400 INVALID_KEEP if the digest is blank, " +
			"and 400 STATE_INVALID for any state other than kept.",
		Handler:  s.putArtifactDecisionStateV2,
		Resource: "state", Kind: kindState,
		Body:        requestBody{Kind: bodyStateUnion, Arms: map[string]any{"kept": keepDecisionStateInput{}}},
		Shape:       routeShape{Status: http.StatusOK, Response: model.DecisionKeep{}},
		OAuthScopes: routeScopeSet{model.ScopePerson, model.ScopeApprove},
		Scope:       scopeProject, ProjectOf: projectPathArtifact,
		IDs: &idRoute{Kind: "artifact", Blocks: true, NotFound: apicode.ArtifactNotFound, BlockNotFound: apicode.BlockNotFound},
		Refusals: documentRefusals(
			undeclaredKeyRefusal, documentMissingRefusal, documentDeletedRefusal, blockMissingRefusal,
			apicode.Refusal{Condition: apicode.DecisionTextMoved, Code: apicode.DecisionChanged},
			apicode.Refusal{Condition: apicode.KeepWithoutDigest, Code: apicode.InvalidKeep},
		),
	}
})

func (s *server) putArtifactDecisionStateV2(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	body := v2Body[keepDecisionStateInput](r)
	if body.TextSHA256 == "" {
		writeError(w, r, apicode.InvalidKeep, "text_sha256 is the text_sha256 the decision was read at")
		return
	}
	document, err := s.loadArtifactForRequest(r.Context(), s.deps.Store.Pool, r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.writeArtifactDecisionKeep(w, r, actor, document, body.TextSHA256, true)
}
