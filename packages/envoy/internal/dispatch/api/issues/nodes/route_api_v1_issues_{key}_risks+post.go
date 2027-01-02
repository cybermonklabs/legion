package nodes

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var RoutePostV1IssuesKeyRisks = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodPost,
	Pattern:     "/api/v1/issues/{key}/risks", Ended: routing.EndedV1,
	Caller:      routing.Caller{Kind: routing.CallerSignedIn},
	Sight:       routing.SightPath,
	Description: "Write one risk under a pre-mortem lens of the issue {lens, heading, early_warning, prevention, prevented_by?, visibility?}: the failure it names, the sign it is seen coming by and what keeps it from happening, as attributes of the risk, placed under the lens by its part_of tuple. prevented_by is the address of a check block that covers the risk, of any issue of the issue's project, a prevented_by tuple, read as the pointer route reads one. A field left blank is 400 RISK_INPUT; a lens the caller may not see under the issue, or a check the caller may not see in any issue, is 404 NOT_FOUND, as one that does not exist; a gone lens is 409 NODE_GONE, naming it; a lens of any kind but pre-mortem, a node that is no lens, a prevented_by at a block that is no check, a prevented_by at a check of another project and a prevented_by at a check of a retired document, whose checks nobody runs, each naming the check by its address, are 400 INVALID_POINTER, the first saying a risk belongs under a lens of kind pre-mortem; visibility author is 403 AUTHOR_NAMES_NOBODY on a credential that proves no author. " + core.BlockIndexOwedDescription("A lens or a prevented_by that is a block", core.BlockIndexOwedResolved) + ". A lens that stands on a deleted document is 410 ARTIFACT_DELETED, naming who deleted the document and when. With no visibility the risk takes its lens's; visibility project under a lens reserved for its author is 400 VISIBILITY_WIDER_THAN_PARENT, naming the risk and the lens, and stores nothing. A refused write stores nothing, and the write appends no event. Answers 201 with the risk: its address dispatch://risk/<uuid>, lens, heading, early_warning, prevention, prevented_by (each check's address), author, created_at, state and visibility. A caller that sent Dispatch-Trees: 1 is also given heading_tree, early_warning_tree and prevention_tree: each of its texts as the tree a reader is shown.",
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).writeRisk(arg0, arg1)
	},
	Successor:  core.SuccessorIs(http.MethodPost, "/issues/{key}/risks"),
	WriteClass: routing.ScopeProject,
	Shape: core.RouteShape{
		Status: http.StatusCreated, Response: issuekit.RiskWritten{}, Request: riskInput{},
		Refusals: []routing.StatusBody{{Status: http.StatusGone, Body: core.ArtifactDeletedBody{}}},
	},
	WithholdsStoredSuccess: withholdsStoredRisk,
})
