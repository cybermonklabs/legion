package documents

import (
	"net/http"
	"reflect"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPut, Pattern: "/artifacts/{id}/decisions/{block_id}/state", Caller: routing.Caller{Kind: routing.CallerPersonApprove}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Description: "Record that the caller, a person, agrees with a decision of the named document as the text they " +
			"read it at (the person and approve scopes): text_sha256 is the decision's own from GET " +
			"/api/v2/issues/{key}/decisions, and a decision whose text changed since is 409 DECISION_CHANGED with " +
			"nothing written (400 INVALID_KEEP for a body without it). {block_id} is the block of an agent's decision " +
			"in that document, so another document's decision at the same block id stays as it is. PUT " +
			"/api/v2/issues/{key}/decisions/{block_id}/state names no document and keeps the decision of the issue's " +
			"oldest one. Answers the keep and appends " +
			"decision.kept, which wakes nobody; a keep of the same text_sha256 by the person who kept it answers the " +
			"keep as it stands and writes nothing, and anybody else's moves the keep to them. 400 STATE_INVALID for " +
			"any other state; 404 ARTIFACT_NOT_FOUND; 410 ARTIFACT_DELETED; a decision marked replaced, " +
			"any other block and every block of a document that no issue holds are 404 " +
			"BLOCK_NOT_FOUND.",
		Handler:  (&Server{Server: s}).putDecisionStateV2,
		Resource: "state", Kind: routing.KindState,
		Body:  routing.RequestBody{Kind: routing.BodyStateUnion, Arms: map[string]reflect.Type{"kept": reflect.TypeFor[core.KeepDecisionStateInput]()}},
		Shape: core.RouteShape{Status: http.StatusOK, Response: model.DecisionKeep{}},
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathArtifact,
		IDs:           &routing.IDRoute{Kind: "artifact", Blocks: true, NotFound: apicode.ArtifactNotFound, BlockNotFound: apicode.BlockNotFound},
		ApproveOnly:   true,
		ApproveStates: []string{"kept"},
		Refusals: core.DocumentRefusals(
			core.UndeclaredKeyRefusal, core.OwnerBusyRefusal, core.DocumentMissingRefusal, documentkit.BlockMissingRefusal, core.DocumentDeletedRefusal,
			apicode.Refusal{Condition: apicode.DecisionTextMoved, Code: apicode.DecisionChanged},
			apicode.Refusal{Condition: apicode.KeepWithoutDigest, Code: apicode.InvalidKeep},
		),
		RefusalForm: routing.RefusalProblem,
	}
})
