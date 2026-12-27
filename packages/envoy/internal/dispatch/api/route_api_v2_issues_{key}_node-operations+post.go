package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/conversationnodes"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type conversationNodeInput struct {
	Actor *model.Actor                  `json:"actor,omitempty"`
	Ops   []conversationnodes.Operation `json:"ops" required:"true" nullable:"false"`
}

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/issues/{key}/node-operations", Auth: authAny, Versions: onlyV2,
		Scope: scopeProject, ProjectOf: projectPathIssue, Sight: sightPath,
		Description: "Apply one transaction of requirement, check and criterion operations on an issue. " +
			"Create takes kind, text and an ordinary source address; a criterion is a block with the criterion supertag. " +
			"A check also names the requirements it serves and its check fields. " +
			"Text, set, move and delete take a node address and may name the revision read by the caller. " +
			"One changed batch emits one quiet issue.updated with changed set to nodes. A refused operation leaves every node and relation as it was.",
		Handler: s.applyConversationNodes, Resource: "node-operations", Kind: kindCollection,
		Body:  requestBody{Kind: bodyJSON, Type: conversationNodeInput{}},
		Shape: routeShape{Status: http.StatusOK, Response: conversationnodes.Written{}},
		Refusals: []apicode.Refusal{
			{Condition: apicode.ConversationOperationInvalid, Code: apicode.NodeOperationInput},
			{Condition: apicode.ConversationKindUnknown, Code: apicode.NodeKindNotServed},
			{Condition: apicode.ConversationSourceMissing, Code: apicode.NodeNeedsSource},
			{Condition: apicode.ConversationControlMissing, Code: apicode.NegativeControlRequired},
			{Condition: apicode.ReferenceNodeMissing, Code: apicode.NotFound},
			{Condition: apicode.ConversationRevisionOld, Code: apicode.NodeChanged},
			{Condition: apicode.ConversationTargetGone, Code: apicode.NodeGone},
			{Condition: apicode.ConversationDeleteRefused, Code: apicode.DeleteNotPermitted},
			{Condition: apicode.OwnerIssueClosed, Code: apicode.IssueClosed},
		},
	}
})
