package documents

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/nodes"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodDelete, Pattern: "/issues/{key}/nodes/{id}", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Description: "Delete the node {id} names and every node that stands under it, in one write. " + nodes.NodeIDText +
			"{id} names a block of a document, or a requirement or a check of the conversation: any other node is 409 " +
			"NODE_NOT_EDITABLE. A block goes out of the text of its document with everything its text holds, and with each check that serves it alone, " +
			"also where another document of the issue holds that check; a lens, a finding or a risk that stands on a removed block goes to gone. " +
			"Each changed document saves a version and appends artifact.version, as POST /api/v2/artifacts/{id}/edits does for a " +
			"delete, and its earlier versions keep the block. A comment thread on the deleted text stays. A result is never deleted: where one is recorded on " +
			"a check the delete would take, the answer is 409 NODE_HAS_RESULT and names the check. An agent without the person " +
			"scope does not delete a block that is, or holds, the block of an answered ask: 409 ANSWERED_ASK_KEPT. The block of an open ask is " +
			"400 INVALID_ASK_BLOCK: answer or resolve the ask first. A requirement or a check of the conversation goes to gone with the " +
			"requirements and the checks that stand under it, as the op delete of POST /api/v2/issues/{key}/node-operations " +
			"writes them, with that op's rules and refusals. A closed issue is 409 ISSUE_CLOSED. " + core.BlockIndexOwedDescription("A node", "the document") +
			". A refused delete writes nothing. Answers 204.",
		Handler:  (&Server{Server: s}).deleteNodeV2,
		Resource: "nodes", Kind: routing.KindItem, Key: "{id}",
		GoingExempt: core.GoingWriteLeftOutToolCall,
		Body:        routing.RequestBody{Kind: routing.BodyJSON, Type: core.ActorInput{}, Optional: true},
		Shape: core.RouteShape{
			Status:   http.StatusNoContent,
			Refusals: []routing.StatusBody{{Status: http.StatusConflict, Body: core.RequirementHasChecksBody{}}},
		},
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathIssue,
		WritesContent: true,
		IDs:           &nodes.NodeIDRoute,
		Refusals: core.DocumentWriteRefusals(core.PlanDocumentWriteRefusals(
			core.UndeclaredKeyRefusal, core.OwnerBusyRefusal, documentkit.IssueMissingRefusal, core.IssueClosedRefusal,
			core.DocumentDeletedRefusal, core.ArtifactNotDocumentRefusal, DocumentLiveRefusal, core.DocumentPastSizeBoundRefusal,
			core.PointerIndexOwedRefusal, core.TargetMissingRefusal, core.AskBlockRefusedRefusal, core.AnsweredAskKeptRefusal,
			nodes.NodeMissingRefusal, nodes.WrittenNodeGoneRefusal,
			apicode.Refusal{Condition: apicode.NodeKindNotEditable, Code: apicode.NodeNotEditable},
			apicode.Refusal{Condition: apicode.NodeResultRecorded, Code: apicode.NodeHasResult},
			apicode.Refusal{Condition: apicode.NodeOperationInvalid, Code: apicode.NodeOperationInput},
			apicode.Refusal{Condition: apicode.NodeDeleteNotOwn, Code: apicode.DeleteNotPermitted},
			apicode.Refusal{Condition: apicode.RequirementChecksStranded, Code: apicode.RequirementHasChecks},
		)...),
	}
})
