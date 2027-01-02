package issues

import (
	"net/http"
	"reflect"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Going: goingapi.Declared{Own: goingapi.OwnApproval, Row: "Keep", Words: map[string]string{"text_sha256": "fingerprint of the decision text"}, Arms: []goingapi.Arm{{Value: "kept", Example: "keep the decision to use Postgres"}}},

		Method: http.MethodPut, Pattern: "/issues/{key}/decisions/{block_id}/state", Caller: routing.Caller{Kind: routing.CallerPersonApprove}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Description: "Record that the caller, a person, agrees with a decision as the text they read it at " +
			"(the person and approve scopes): text_sha256 is the decision's own from GET " +
			"/api/v2/issues/{key}/decisions, and a decision whose text changed since is 409 DECISION_CHANGED with " +
			"nothing written (400 INVALID_KEEP for a body without it). {block_id} is the block of an agent's decision, " +
			"a decision block of one of the issue's documents (the oldest document that is not deleted and holds a " +
			"decision at that block id; where only deleted documents hold one, 410 ARTIFACT_DELETED). Each person's agreement " +
			"stands until they take it back, beside those of " +
			"others and, once the text changes, beside their own with the new text; the person's own agreement replaces " +
			"one that their agent made, and no agent's replaces the person's own. Answers the caller's agreement and " +
			"appends decision.kept, which wakes nobody, where the agreement changed: a write that leaves the standing " +
			"agreement with that text and the agent it names as they are appends nothing. 400 STATE_INVALID for any other state; a decision marked replaced " +
			"and any other block are 404 BLOCK_NOT_FOUND; " +
			"404 ISSUE_NOT_FOUND.",
		Handler:  (&Server{Server: s}).putDecisionStateV2,
		Resource: "state", Kind: routing.KindState,
		Body:        routing.RequestBody{Kind: routing.BodyStateUnion, Arms: map[string]reflect.Type{"kept": reflect.TypeFor[keepDecisionStateInput]()}},
		Shape:       core.RouteShape{Status: http.StatusOK, Response: model.DecisionKeep{}},
		ApproveOnly: true, ApproveStates: []string{"kept"},
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathIssue,
		IDs: &routing.IDRoute{Reason: "a decision's block id, which names a block of one of the issue's documents; " +
			"the path names no document to resolve a prefix within"},
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.OwnerBusyRefusal, documentkit.IssueMissingRefusal, documentkit.BlockMissingRefusal, core.DocumentDeletedRefusal,
			{Condition: apicode.DecisionTextMoved, Code: apicode.DecisionChanged},
			{Condition: apicode.KeepWithoutDigest, Code: apicode.InvalidKeep},
		},
	}
})
