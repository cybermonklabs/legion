package asks

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

<<<<<<< refs/x/p316f:packages/envoy/internal/dispatch/api/asks/route_api_v1_artifacts_{id}_asks+post.go
var RoutePostV1ArtifactsIdAsks = core.DeclareRoute(core.RouteDecl{
=======
var _ = core.DeclareRoute(core.RouteDecl{
>>>>>>> refs/x/c2real10:packages/envoy/internal/dispatch/api/route_api_v1_artifacts_{id}_asks+post.go
	Method:  http.MethodPost,
	Pattern: "/api/v1/artifacts/{id}/asks",
	Caller:  core.CallerRule{Kind: core.CallerSignedInForAPI},
	Sight:   core.SightPathForAPI,
	Description: "Open an ask on a document. asked_of names a signed-in person's email; otherwise the project default receives the ask. After the write commits, a related-item check searches the document's project for the question and waits at most 5 seconds; the response's advice.suggestions says whether it found related items (outcome, with the reason in missing when not made), how it searched, and the three items most like it with each ask item's answer state. An issue's document, its decisions document included, is 400 ARTIFACT_LINKED whether or not it is retired, naming its issue's routes: ask on it through POST /api/v1/issues/{key}/asks. An ask anchored in a retired document, which takes no new text, is 409 DOCUMENT_RETIRED and writes nothing." +
		" The document must not belong to an issue or to an agent conversation. An asked_of email nobody has signed in with is " +
		"400 ASSIGNEE_NOT_ALLOWED and creates nothing. " + issuekit.LimitedAssigneeDescription + issuekit.LimitedLinkMentionDescription,
	Handler: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: apiMoveServer}).openDocumentAsk(arg0, arg1)
	},
	Replay: func(apiMoveServer *core.Server) core.KeyedReplay {
		return core.ReplayKeptOrRecovered(apiMoveServer, (&Server{Server: apiMoveServer}).replayDocumentAsk)
	},
	Successor:  core.SuccessorIs(http.MethodPost, "/artifacts/{id}/asks"),
	WriteClass: core.ScopeProjectForAPI,
	ID:         &core.IdRoute{Kind: "artifact", NotFound: apicode.ArtifactNotFound},
	Shape: core.RouteShape{
		Status: http.StatusCreated, Response: displaymodel.AskMentionResponse{}, Request: askroutes.CreateAskInput{}, Advice: displaymodel.WriteAdvice{},
	},
})
