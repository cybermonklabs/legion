package issues

import (
	"net/http"
	"reflect"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPut, Pattern: "/issues/{key}/decisions/{block_id}/state", Caller: core.CallerRule{Kind: core.CallerPersonApproveForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightPathForAPI,
		Description: "Record that the caller, a person, agrees with a decision as the text they read it at " +
			"(the person and approve scopes): text_sha256 is the decision's own from GET " +
			"/api/v2/issues/{key}/decisions, and a decision whose text changed since is 409 DECISION_CHANGED with " +
			"nothing written (400 INVALID_KEEP for a body without it). {block_id} is the block of an agent's decision, " +
			"a decision block of one of the issue's documents (the oldest document that is not deleted and holds a " +
			"decision at that block id; where only deleted documents hold one, 410 ARTIFACT_DELETED), on whose node " +
			"the keep appends a kept_by tuple to the caller and a kept_text_sum value holding the " +
			"sum, with the decision_keeps row as their projection, as POST /api/v1/artifacts/{id}/blocks/{block_id}/keep " +
			"does; until the decisions step retires it, it may also be a section heading of the issue's decisions " +
			"document an earlier release stored, outside `## Replaced`, whose keep is that row alone. Answers the keep " +
			"and appends decision.kept, which wakes nobody; a keep of the same " +
			"text_sha256 by the person who kept it answers the keep as it stands and writes nothing, and anybody " +
			"else's moves the keep to them. 400 STATE_INVALID for any other state; a decision marked replaced, a " +
			"heading of a retired decisions document and any other block are 404 BLOCK_NOT_FOUND; " +
			"404 ISSUE_NOT_FOUND.",
		Handler:  (&Server{Server: s}).putDecisionStateV2,
		Resource: "state", Kind: core.KindStateForAPI,
		Body:        core.RequestBodyForAPI{Kind: core.BodyStateUnionForAPI, Arms: map[string]reflect.Type{"kept": reflect.TypeFor[keepDecisionStateInput]()}},
		Shape:       core.RouteShape{Status: http.StatusOK, Response: model.DecisionKeep{}},
		ApproveOnly: true, ApproveStates: []string{"kept"},
		Scope: core.ScopeProjectForAPI, ProjectOf: core.ProjectPathIssueForAPI,
		IDs: &core.IdRoute{Reason: "a decision's block id, which names a block of one of the issue's documents; " +
			"the path names no document to resolve a prefix within"},
		Refusals: core.DocumentRefusals(
			core.UndeclaredKeyRefusal, documentkit.IssueMissingRefusal, documentkit.BlockMissingRefusal, core.DocumentDeletedRefusal,
			apicode.Refusal{Condition: apicode.DecisionTextMoved, Code: apicode.DecisionChanged},
			apicode.Refusal{Condition: apicode.KeepWithoutDigest, Code: apicode.InvalidKeep},
		),
		Going:       goingapi.Declared{Own: goingapi.OwnApproval, Row: "Keep", Words: map[string]string{"text_sha256": "fingerprint of the decision text"}, Arms: []goingapi.Arm{{Value: "kept", Example: "keep the decision to use Postgres"}}},
		RefusalForm: core.RefusalProblem,
	}
})
