package documents

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodDelete,
	Pattern:     "/api/v1/artifacts/{id}/subscribers/{session_id}",
	Caller:      core.CallerRule{Kind: core.CallerSubscriptionRemoverForAPI},
	Sight:       core.SightPathForAPI,
	Description: "Ask a session's own program to end the session's subscription to a document. A person asks it for any session, at a browser or with a credential that holds the person scope; a session asks it for itself alone, with a credential that proves the session and needs no scope. Every other credential is refused with 403, before the Envoy listener is asked: ACTOR_SESSION_MISMATCH where it proves the session and actor names another, else OAUTH_SCOPE_REQUIRED. A credential that holds the person scope, unlike a browser's sign-in, is also refused a session a secrets-broker token proved last for another person (403 ACTOR_SESSION_MISMATCH). It is a request, answered 202 with the write's recipients in write_recipients: one subscription.remove_requested without pending: true is appended on the document, and it stays open until the program's report, subscription.removed with reported: true. A page that names its build and not the capability unsubscribe-request is refused with 409 EARLIER_PAGE_REFUSED. A document that does not exist is 404 ARTIFACT_NOT_FOUND, and a document of a project the caller does not see, whatever scopes its credential holds, is answered exactly as one that does not exist, and the Envoy listener is not asked.",
	Handler: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: apiMoveServer}).unsubscribeArtifactSession(arg0, arg1)
	},
	GoingExempt: core.GoingWriteNoToolYet,
	Successor:   core.SuccessorIs(http.MethodDelete, "/artifacts/{id}/subscribers/{session_id}"),
	WriteClass:  core.ScopeProjectForAPI,
	ID:          &core.IdRoute{Kind: "artifact", NotFound: apicode.ArtifactNotFound},
	Shape:       core.RouteShape{Status: http.StatusAccepted, Response: conversationkit.UnsubscribeAnswer{}, Request: core.ActorInput{}, OptionalRequest: true},
})
