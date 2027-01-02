package nodes

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPut, Pattern: "/issues/{key}/nodes/{id}/state", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Description: "Write the node state of the node {id} names {state, actor?}. " + nodeIDText +
			"settled accepts a proposed node: a node at any other state is 409 NODE_NOT_PROPOSED, so an acceptance sent twice is " +
			"refused the second time unless both carry one Idempotency-Key. A person accepts any proposal, and any other " +
			"caller only one whose recorded author is the author its credential proves; else 403 SETTLE_NOT_PERMITTED, naming " +
			"the node. proposed, overtaken and live go on any node the store holds that is not gone; a move out of proposed or " +
			"settled, or into proposed, takes the same caller rule as an acceptance, else 403 STATE_NOT_PERMITTED, and a write of the state " +
			"the node holds writes nothing and takes no caller rule. gone goes only on a lens, a finding, a risk or a " +
			"constraint, is a person's alone (403 STATE_NOT_PERMITTED, in the same words whatever stands under the node), and " +
			"takes with it every node that stands under it, those the caller may not see included, except a statement, " +
			"a check and what stands under those. gone is final: any write on " +
			"a gone node is 409 NODE_GONE, naming it, and so is one on a lens whose recorded document row no longer stands at " +
			"its document's address, or on a node under one. A state that is none of the five, or none at all, is 400 " +
			"INVALID_ATTRIBUTE_VALUE. gone on any other node, any state on a recorded result, and any state but settled on a " +
			"block of an ask, a comment or a message are 409 NODE_STATE_NOT_WRITABLE. Any state on the block of an :::ask block " +
			"of a document is 409 ASK_HOLDS_STATE, naming the ask whose node holds the state, or saying no ask holds " +
			"it yet: write the state on the ask. A node the caller may not see under the issue is 404 NOT_FOUND, gone or not, in " +
			"the words a node nobody wrote answers but for the id. " + core.BlockIndexOwedDescription("A block", core.BlockIndexOwedResolved) +
			". A node that stands on a deleted document is 410 ARTIFACT_DELETED, naming who deleted the document and when. An " +
			"issue that does not exist, and one the caller may not see, are the same 404 ISSUE_NOT_FOUND. A refused write stores " +
			"nothing. The write appends no event but one node.changed of the issue for a statement or a check. Answers 200 " +
			"{node: {address, kind, state, visibility}, previous}, previous the state it held before.",
		Handler:  (&Server{Server: s}).putNodeStateV2,
		Resource: "state", Kind: routing.KindState,
		GoingExempt: core.GoingWriteLeftOutToolCall,
		Body:        routing.RequestBody{Kind: routing.BodyJSON, Type: nodeStateV2Input{}},
		Shape:       core.RouteShape{Status: http.StatusOK, Response: issuekit.NodeStateWritten{}},
		Scope:       routing.ScopeProject, ProjectOf: routing.ProjectPathIssue,
		WithholdsStoredSuccess: func(r *http.Request, stored []byte) (bool, error) {
			return withholdsStoredNodeState(s, r, stored)
		},
		IDs: &nodeIDRoute,
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.OwnerBusyRefusal, core.DocumentDeletedRefusal, documentkit.IssueMissingRefusal,
			nodeAttributeInvalidRefusal, nodeMissingRefusal, writtenNodeGoneRefusal, nodeBlockIndexOwedRefusal,
			{Condition: apicode.NodeNotAtProposed, Code: apicode.NodeNotProposed},
			{Condition: apicode.SettleByOther, Code: apicode.SettleNotPermitted},
			{Condition: apicode.StateMoveByOther, Code: apicode.StateNotPermitted},
			{Condition: apicode.NodeStateFixed, Code: apicode.NodeStateNotWritable},
			{Condition: apicode.AskBlockState, Code: apicode.AskHoldsState},
		},
	}
})
