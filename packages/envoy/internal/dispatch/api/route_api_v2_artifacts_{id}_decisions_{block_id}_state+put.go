package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPut, Pattern: "/artifacts/{id}/decisions/{block_id}/state", Auth: authAny, Versions: onlyV2,
		Description: "Record that the caller, a person, agrees with a decision of the document {id} as the text they read " +
			"it at (the person and approve scopes): text_sha256 is the decision's own from GET " +
			"/api/v2/issues/{key}/decisions, on the entry whose document is this one, and a decision whose text changed " +
			"since is 409 DECISION_CHANGED with nothing written (400 INVALID_KEEP for a body without it). {block_id} is " +
			"the block of an agent's decision, a decision block of this document, which this route keeps though another " +
			"document of the issue holds a decision under the same block id; on its node the keep appends a kept_by " +
			"tuple to the caller and a kept_text_sum value holding the sum, with the decision_keeps row as their " +
			"projection, as POST /api/v1/artifacts/{id}/blocks/{block_id}/keep does; until the decisions step retires " +
			"it, it may also be a section heading of the issue's decisions document an earlier release stored, outside " +
			"`## Replaced`, whose keep is that row alone. Answers the keep and appends decision.kept, which wakes " +
			"nobody; a keep of the same text_sha256 by the person who kept it answers the keep as it stands and writes " +
			"nothing, and anybody else's moves the keep to them. PUT /api/v2/issues/{key}/decisions/{block_id}/state " +
			"keeps the decision of the oldest of the issue's documents that holds one at the block id. 400 " +
			"STATE_INVALID for any other state; a decision marked replaced, a heading of a retired decisions document, " +
			"any other block and a document of no issue are 404 BLOCK_NOT_FOUND; 404 ARTIFACT_NOT_FOUND.",
		Handler:  s.putDocumentDecisionStateV2,
		Resource: "state", Kind: kindState,
		Body:        requestBody{Kind: bodyStateUnion, Arms: map[string]any{"kept": keepDecisionStateInput{}}},
		Shape:       routeShape{Status: http.StatusOK, Response: model.DecisionKeep{}},
		OAuthScopes: routeScopeSet{model.ScopePerson, model.ScopeApprove},
		Scope:       scopeProject, ProjectOf: projectPathArtifact,
		IDs: &idRoute{
			Kind: "artifact", Blocks: true, NotFound: apicode.ArtifactNotFound, BlockNotFound: apicode.BlockNotFound,
		},
		Refusals: documentRefusals(
			undeclaredKeyRefusal, documentMissingRefusal, blockMissingRefusal,
			apicode.Refusal{Condition: apicode.DecisionTextMoved, Code: apicode.DecisionChanged},
			apicode.Refusal{Condition: apicode.KeepWithoutDigest, Code: apicode.InvalidKeep},
		),
	}
})
