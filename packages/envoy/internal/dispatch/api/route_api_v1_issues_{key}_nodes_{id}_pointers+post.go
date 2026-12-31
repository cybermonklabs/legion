package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var routePostV1IssuesKeyNodesIdPointers = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodPost,
	Pattern:     "/api/v1/issues/{key}/nodes/{id}/pointers",
	Caller:      core.CallerRule{Kind: core.CallerSignedInForAPI},
	Sight:       core.SightPathForAPI,
	Description: "Append, retract or retarget one pointer tuple out of the node {id} names {kind, action, to, from?}. kind is has_kind (a lens to its lens_kind, to and a retarget's from being lens_kind ids), triggered_by (a lens to a lens of the issue invoked before it, which asked for it), constrained_by (a requirement block to a constraint of the issue or of the catalogue), prevented_by (a risk to a check block of any issue of the issue's project, to and a retarget's from alike, as the pre-mortem conversion writes one), duplicate_of (an issue to another issue) or filed_from (an issue to a comment, ask or message in its project). Each issue holds at most one link of each of the latter two kinds. action append asserts a tuple at to, retract retracts the one at to, and retarget moves the one at from to to, retracting the old and asserting the new in one write and touching no part_of tuple. {id} is the node's store address under the issue, percent-encoded as one path segment. The store holds each tuple to its type rule: a far end of a type the rule does not allow, a prevented_by at a check of another project than the risk's or of a retired document, naming the check by its address, a triggered_by at the lens itself or at a lens not invoked before it (by the seq of each lens's first part_of tuple, the order GET /api/v1/lenses answers a node's lenses in), naming both lenses by address, and a lens left with no kind are 400 INVALID_POINTER, so no triggered_by closes a cycle; a second distinct duplicate_of or filed_from, a second has_kind, and a retarget of a pre-mortem lens's has_kind away from pre-mortem, are 409 POINTER_ALREADY_ASSERTED, one body whatever hangs under the lens; a retraction or a retarget of a tuple the node does not hold is 404 NOT_FOUND. A node the caller may not see under the issue, and a far end the caller may not see under the issue (prevented_by, duplicate_of and filed_from may cross issues), answer 404 NOT_FOUND, as one that does not exist, and so does a far end that is gone; a gone node {id} is 409 NODE_GONE, naming it, since gone is final; a has_kind at an id no lens_kind node holds is 400 INVALID_POINTER; part_of, which moves through the node's parent route, or any other kind or action, is 400 POINTER_INPUT. " + core.BlockIndexOwedDescription("A node {id}, a to or a from that is a block", core.BlockIndexOwedResolved) + ". A node {id} that stands on a deleted document - the document's own node, or a lens, a finding or a risk that stands on it - is 410 ARTIFACT_DELETED, naming who deleted the document and when. A refused write stores nothing, and the write appends no event. Answers 200 {node, kind, action, to, from}, each end with its address, kind, state and visibility, from null but for a retarget.",
	Handler: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&server{Server: apiMoveServer}).writePointer(arg0, arg1)
	},
	WriteClass: core.ScopeProjectForAPI,
	ID:         &core.IdRoute{Reason: "a node's store address under the issue, which FindNodeUnderIssue decodes and no prefix shortens"},
	Shape: core.RouteShape{
		Status: http.StatusOK, Response: pointerWritten{}, Request: pointerInput{},
		Refusals: []core.RouteAnswer{{Status: http.StatusGone, Body: core.ArtifactDeletedBody{}}},
	},
})
