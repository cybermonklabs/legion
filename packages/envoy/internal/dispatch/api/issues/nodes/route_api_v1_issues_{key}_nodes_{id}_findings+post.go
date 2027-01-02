package nodes

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var RoutePostV1IssuesKeyNodesIdFindings = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodPost,
	Pattern:     "/api/v1/issues/{key}/nodes/{id}/findings", Ended: routing.EndedV1,
	Caller:      routing.Caller{Kind: routing.CallerSignedIn},
	Sight:       routing.SightPath,
	Description: "Add one finding to a lens {text, visibility?}: a block node under the lens {id} names, at a random block id, addressed dispatch://lens/<uuid>#b-<id>, after every finding the lens holds. {id} is the lens's store address under the issue (lens/<uuid>, or its dispatch:// address), percent-encoded as one path segment; a node the caller may not see under the issue is 404 NOT_FOUND, a gone one 409 NODE_GONE, naming it, and a node that is no lens 400 INVALID_POINTER; visibility author is 403 AUTHOR_NAMES_NOBODY on a credential that proves no author. " + core.BlockIndexOwedDescription("A block", core.BlockIndexOwedResolved) + ". A lens that stands on a deleted document is 410 ARTIFACT_DELETED, naming who deleted the document and when. With no visibility the finding takes its lens's; visibility project under a lens reserved for its author is 400 VISIBILITY_WIDER_THAN_PARENT, naming the finding and the lens, and stores nothing. An empty text is 400 FINDING_INPUT. A refused write stores nothing, and the write appends no event. Answers 201 with the finding: its address, id, block_id, its lens's address, text, author, created_at, state and visibility. A caller that sent Dispatch-Trees: 1 is also given text_tree, the text as the tree a reader is shown.",
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).addLensFinding(arg0, arg1)
	},
	Successor:  core.SuccessorIs(http.MethodPost, "/issues/{key}/nodes/{id}/findings"),
	WriteClass: routing.ScopeProject,
	ID:         &routing.IDRoute{Reason: "a node's store address under the issue, which FindNodeUnderIssue decodes and no prefix shortens"},
	Shape: core.RouteShape{
		Status: http.StatusCreated, Response: issuekit.LensFinding{}, Request: lensFindingInput{},
		Refusals: []routing.StatusBody{{Status: http.StatusGone, Body: core.ArtifactDeletedBody{}}},
	},
	WithholdsStoredSuccess: withholdsStoredFinding,
})
