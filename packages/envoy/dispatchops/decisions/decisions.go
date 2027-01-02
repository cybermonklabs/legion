// Package decisions declares the operation that keeps a decision. Package issues of
// internal/dispatch/api holds its handler (DecisionOperations).
package decisions

import (
	"net/http"
	"reflect"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// Operations is the module's set.
var Operations = routing.NewSet("decisions", routing.Policy{})

var Keep = routing.Declare(Operations, routing.Operation[KeepInput, KeepAnswer]{
	Huma: huma.Operation{
		Method: http.MethodPut,
		Path:   "/issues/{key}/decisions/{block_id}/state",
		Description: "Record that the caller, a person, agrees with a decision as the text they read it at " +
			"(the person and approve scopes): text_sha256 is the decision's own from GET " +
			"/api/v2/issues/{key}/decisions, and a decision whose text changed since is 409 DECISION_CHANGED with " +
			"nothing written (400 INVALID_KEEP for an empty one). {block_id} is the block of an agent's decision, " +
			"a decision block of one of the issue's documents (the oldest document that is not deleted and holds a " +
			"decision at that block id; where only deleted documents hold one, 410 ARTIFACT_DELETED). Each person's agreement " +
			"stands until they take it back, beside those of " +
			"others and, once the text changes, beside their own with the new text; the person's own agreement replaces " +
			"one that their agent made, and no agent's replaces the person's own. Answers the caller's agreement and " +
			"appends decision.kept, which wakes nobody, where the agreement changed: a write that leaves the standing " +
			"agreement with that text and the agent it names as they are appends nothing. 400 INVALID_INPUT for any other state; a decision marked replaced " +
			"and any other block are 404 BLOCK_NOT_FOUND; " +
			"404 ISSUE_NOT_FOUND.",
	},
	Policy: routing.Policy{
		Versions:    routing.OnlyV2,
		Caller:      routing.Caller{Kind: routing.CallerPersonApprove},
		Sight:       routing.SightPath,
		ApproveOnly: true, ApproveStates: []string{kept},
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathIssue,
		Resource: "state", Kind: routing.KindState,
		IDs: &routing.IDRoute{Reason: "a decision's block id, which names a block of one of the issue's documents; " +
			"the path names no document to resolve a prefix within"},
		Refusals: []apicode.Refusal{
			{Condition: apicode.OwnerBusy, Code: apicode.EditQueueFull},
			{Condition: apicode.IssueMissing, Code: apicode.IssueNotFound},
			{Condition: apicode.BlockMissing, Code: apicode.BlockNotFound},
			{Condition: apicode.DocumentDeleted, Code: apicode.ArtifactDeleted},
			{Condition: apicode.DecisionTextMoved, Code: apicode.DecisionChanged},
			{Condition: apicode.KeepWithoutDigest, Code: apicode.InvalidKeep},
			{Condition: apicode.ValueInvalid, Code: apicode.InvalidInput},
		},
	},
	Body: routing.BodyForm{Kind: routing.BodyStateUnion, Arms: map[string]reflect.Type{kept: reflect.TypeFor[KeepDecisionStateInput]()}},
})

const kept = "kept"

// KeepInput holds a KeepDecisionStateInput as its body.
type KeepInput struct {
	routing.Chain
	Key     string `path:"key"`
	BlockID string `path:"block_id"`
	Body    any
}

type KeepDecisionStateInput struct {
	State      string `json:"state"`
	TextSHA256 string `json:"text_sha256" required:"true"`
}

type KeepAnswer struct{ Body model.DecisionKeep }
