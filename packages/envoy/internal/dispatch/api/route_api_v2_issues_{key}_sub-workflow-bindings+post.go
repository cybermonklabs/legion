package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

const subWorkflowBindingPattern = "/issues/{key}/sub-workflow-bindings"

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method:      http.MethodPost,
		Pattern:     subWorkflowBindingPattern,
		Auth:        authAny,
		Versions:    onlyV2,
		Description: "Create and bind an inline view of a task. The parent's proven Legion daemon sends Idempotency-Key, view: true and the source document and version. A repeat returns the same child and reservation revision.",
		Handler:     s.bindSubWorkflow,
		Resource:    "sub-workflow-bindings",
		Kind:        kindCollection,
		NoCommand:   "Only the parent's Legion daemon creates its inline view.",
		Body:        requestBody{Kind: bodyJSON, Type: subWorkflowBindingInput{}},
		Shape:       routeShape{Status: http.StatusOK, Response: subWorkflowReceipt{}},
		Scope:       scopeProject,
		ProjectOf:   projectPathIssue,
		Replay:      replayKeptOrRecovered(s, replaySubWorkflowBinding),
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal, issueMissingRefusal, parentStatusConflictRefusal, parentLoopRefusal, dependencyLoopRefusal,
			{Condition: apicode.ParentInvalid, Code: apicode.ParentInput},
			{Condition: apicode.ParentChainTooDeep, Code: apicode.ParentTooDeep},
			{Condition: apicode.ParentLockContended, Code: apicode.ParentContended},
			{Condition: apicode.SubWorkflowInputInvalid, Code: apicode.InvalidBody},
			{Condition: apicode.SubWorkflowBindingForbidden, Code: apicode.RoleHolderForbidden},
			{Condition: apicode.SubWorkflowBindingConflicts, Code: apicode.SubWorkflowBindingConflict},
		},
	}
})
