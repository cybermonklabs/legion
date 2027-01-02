package nodes

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Going: goingapi.Declared{Row: "Add a finding to", Records: map[string]string{"id": "GET /lenses?on=dispatch://{key}"}, Words: map[string]string{"id": "lens", "text": "finding"}, Example: "add a finding to the security lens: the reset token never expires"},

		Method: http.MethodPost, Pattern: "/issues/{key}/nodes/{id}/findings", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Description: "Add one finding to the lens {id} names {text, visibility?}, after every finding the lens holds: a " +
			"block node under the lens, addressed dispatch://lens/<uuid>#b-<id>. " + nodeIDText +
			"A node the caller may not see under the issue is 404 NOT_FOUND, as one that does not exist, a gone one 409 " +
			"NODE_GONE, naming it, and a node that is no lens 400 INVALID_POINTER. An empty text is 400 FINDING_INPUT. A " +
			"visibility other than project and author is 400 INVALID_ATTRIBUTE_VALUE, and author is 403 AUTHOR_NAMES_NOBODY " +
			"on a credential that proves no author. " + core.BlockIndexOwedDescription("A block", core.BlockIndexOwedResolved) +
			". A lens that stands on a deleted document is 410 ARTIFACT_DELETED, naming who deleted the document and when. " +
			"With no visibility the finding takes its lens's; visibility project under a lens reserved for its author is 400 " +
			"VISIBILITY_WIDER_THAN_PARENT, naming the finding and the lens. An issue that does not exist, and one the caller " +
			"may not see, are the same 404 ISSUE_NOT_FOUND. A refused write stores nothing, and the write appends no event. " +
			"Answers 201 with the finding: its address, id, block_id, its lens's address, text, author, created_at, state " +
			"and visibility. Dispatch-Trees: 1 adds text_tree.",
		Handler:  (&Server{Server: s}).addLensFindingV2,
		Resource: "findings", Kind: routing.KindCollection,
		Body:  routing.RequestBody{Kind: routing.BodyJSON, Type: lensFindingInput{}},
		Shape: core.RouteShape{Status: http.StatusCreated, Response: issuekit.LensFinding{}},
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathIssue,
		WithholdsStoredSuccess: func(r *http.Request, stored []byte) (bool, error) {
			return withholdsStoredFinding(s, r, stored)
		},
		IDs: &nodeIDRoute,
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.OwnerBusyRefusal, core.DocumentDeletedRefusal, documentkit.IssueMissingRefusal,
			{Condition: apicode.FindingInputInvalid, Code: apicode.FindingInput},
			nodeMissingRefusal, writtenNodeGoneRefusal, nodeBlockIndexOwedRefusal, pointerRuleRefusal,
			visibilityWiderRefusal, nodeAttributeInvalidRefusal, authorProvedRefusal,
		},
	}
})
