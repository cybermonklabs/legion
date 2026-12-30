package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var routePostV1AsksIdResolve = core.DeclareRoute(core.RouteDecl{
	OwnerRules: []store.OwnerRule{store.OwnerWalksIssueTree, store.OwnerWritesTextReferences, store.OwnerJudgesChecks, store.OwnerMaintainsDocumentAnchors, store.OwnerMaintainsDocumentWork, store.OwnerStatesDerivedGraph},
	Method:     http.MethodPost,
	Pattern:    "/api/v1/asks/{id}/resolve",
	Caller:     core.CallerRule{Kind: core.CallerSignedInForAPI},
	Sight:      core.SightPathForAPI,
	Description: "Retract or resolve an ask without answering it (kind retracted or resolved; withdrawn is written only by an issue's close, and an ask on a closed issue is 409 ISSUE_CLOSED); a block ask's block records it too. An approval request is closed only by the session that asked for it or a credential holding the person scope (any other session is 403 NOT_AUTHOR), and any other ask by any caller, a bearer naming its session in actor. A token the secrets broker minted for a person's pod holds the person scope but is not the person: its close of an approval request another session asked for is 403 PERSON_POD_TOKEN. A person who will not answer declines instead, on a route of their own, POST /api/v1/asks/{id}/decline." +
		" Supply kind and a nonempty reason to retract or resolve an open ask. For a block ask, the write " +
		"updates the stored block state without applying the document growth limits. An oversized document " +
		"does not prevent resolution. A reason that starts with removed from the document in version returns " +
		"400 INVALID_RESOLUTION. The prefix identifies a retraction that settlement can undo when the block " +
		"returns. Only retracted and resolved are accepted. Other kinds return 400 INVALID_RESOLUTION. Issue " +
		"closure writes withdrawn. POST /api/v1/asks/{id}/decline writes declined. The approval-author " +
		"check runs inside the close's transaction after its state checks: an ask already closed returns " +
		"409 ASK_RESOLVED to every caller. A refused close leaves the approval request open in the person's " +
		"Inbox. The successor PUT /api/v2/asks/{id}/state accepts resolved or retracted and holds an approval " +
		"request to the same author rule (403 NOT_AUTHOR).",
	Handler:    askRoute((*askroutes.Routes).Resolve),
	Successor:  core.SuccessorIs(http.MethodPut, "/asks/{id}/state"),
	WriteClass: core.ScopeProjectForAPI,
	ID:         &core.IdRoute{Kind: "ask", NotFound: apicode.NotFound},
	HidesRow:   core.MissingRowV1,
	Shape:      core.RouteShape{Status: http.StatusOK, Response: displaymodel.ShapedAsk{}, Request: askroutes.ResolveAskInput{}},

	DecisionBlockExempt: "a resolution's reason is a person's or a session's own wording on an ask that already reached a person",
})
