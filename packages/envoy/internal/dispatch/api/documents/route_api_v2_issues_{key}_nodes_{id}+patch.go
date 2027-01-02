package documents

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/nodes"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPatch, Pattern: "/issues/{key}/nodes/{id}", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Description: "Move the node {id} names {parent, after?, actor?}. " + nodes.NodeIDText +
			"parent and after take the same addresses, and parent also the issue, dispatch://{key}, and a document of it. after " +
			"names the node right above the new place among the nodes that stand right under parent; without it, or where it names " +
			"parent itself, the node goes first. {id} names a block of a document, or a requirement or a check of the conversation: " +
			"any other node is 409 NODE_NOT_EDITABLE. A block moves in the text of its document, with everything its text holds, keeps " +
			"its id and its words, and the write saves a version and appends artifact.version, as POST /api/v2/artifacts/{id}/edits " +
			"does for a move. Its parent is the issue, for a block of the spec, the verification document or the plan, its " +
			"document, or a block of its document; a check that serves one requirement alone stands under that requirement in " +
			"whatever document it is written. A parent or an after that names no such node, one that does not exist and one the caller may not read " +
			"among them, is 400 UNDER_INPUT. 400 INSERT_DOES_NOT_FIT where the text of the parent cannot hold the block: a " +
			"requirement, a check, a plan task and an ask hold words and no other block, a callout and a decision hold blocks. " +
			"409 NODE_UNDER_ITSELF where parent is the node or stands under it. An agent without the person scope does not move a " +
			"block that is, or holds, the block of an answered ask: 409 ANSWERED_ASK_KEPT. A requirement or a check of the " +
			"conversation moves as the op move of POST /api/v2/issues/{key}/node-operations moves it, with that op's rules and " +
			"refusals. A closed issue is 409 ISSUE_CLOSED. " + core.BlockIndexOwedDescription("A node", "the document") +
			". A refused move writes nothing. Answers 200 {node: {address, kind, state, visibility}, changed}; changed is false where " +
			"the node already stood there, and then no version and no event is written.",
		Handler:  (&Server{Server: s}).moveNodeV2,
		Resource: "nodes", Kind: routing.KindItem, Key: "{id}",
		GoingExempt: core.GoingWriteLeftOutToolCall,
		Body:        routing.RequestBody{Kind: routing.BodyJSON, Type: moveNodeV2Input{}},
		Shape:       core.RouteShape{Status: http.StatusOK, Response: NodeMoved{}},
		Authorities: routing.AnyoneChanges("parent", "after"),
		Scope:       routing.ScopeProject, ProjectOf: routing.ProjectPathIssue,
		WritesContent: true,
		WithholdsStoredSuccess: func(r *http.Request, stored []byte) (bool, error) {
			return withholdsStoredNodeMove(s, r, stored)
		},
		IDs: &nodes.NodeIDRoute,
		Refusals: core.DocumentWriteRefusals(core.PlanDocumentWriteRefusals(
			core.UndeclaredKeyRefusal, core.OwnerBusyRefusal, documentkit.IssueMissingRefusal, core.IssueClosedRefusal,
			core.DocumentDeletedRefusal, core.ArtifactNotDocumentRefusal, DocumentLiveRefusal, core.DocumentPastSizeBoundRefusal,
			core.PointerIndexOwedRefusal, core.TargetMissingRefusal, core.AskBlockRefusedRefusal, core.AnsweredAskKeptRefusal,
			nodes.NodeMissingRefusal, nodes.WrittenNodeGoneRefusal,
			apicode.Refusal{Condition: apicode.NodeKindNotEditable, Code: apicode.NodeNotEditable},
			conversationkit.UnderRefusal, conversationkit.AfterRefusal,
			apicode.Refusal{Condition: apicode.InsertParentCannotHold, Code: apicode.InsertDoesNotFit},
			apicode.Refusal{Condition: apicode.EditOpInvalid, Code: apicode.InvalidOp},
			apicode.Refusal{Condition: apicode.NodeUnderItsOwnTree, Code: apicode.NodeUnderItself},
			apicode.Refusal{Condition: apicode.NodeSourceIneligible, Code: apicode.NodeNeedsSource},
			apicode.Refusal{Condition: apicode.RequirementChecksStranded, Code: apicode.RequirementHasChecks},
		)...),
	}
})
