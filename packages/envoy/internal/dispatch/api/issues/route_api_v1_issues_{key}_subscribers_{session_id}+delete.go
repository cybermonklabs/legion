package issues

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodDelete,
	Pattern:     "/api/v1/issues/{key}/subscribers/{session_id}",
	Caller:      routing.Caller{Kind: routing.CallerSubscriptionRemover},
	Sight:       routing.SightPath,
	Description: "Ask a session's own program to end the session's subscription to an issue. A person asks it for any session that they may see, at a browser or with a credential that holds the person scope; a session asks it for itself alone, with a credential that proves the session and needs no scope. Every other credential is refused with 403, before the Envoy listener is asked: ACTOR_SESSION_MISMATCH where it proves the session and actor names another, else OAUTH_SCOPE_REQUIRED. A credential that holds the person scope, unlike a browser's sign-in, is also refused a session that the caller sees and a secrets-broker token proved last for another person (403 ACTOR_SESSION_MISMATCH). It is a request, answered 202 with the write's recipients in write_recipients: one subscription.remove_requested without pending: true is appended on the issue, and it stays open until the program's report, subscription.removed with reported: true. A page that names its build and not the capability unsubscribe-request is refused with 409 EARLIER_PAGE_REFUSED. A session the caller may not see is answered as one that is not subscribed, whatever it follows: 404 SUBSCRIBER_NOT_FOUND, or the listener's own failure. An issue whose project the caller cannot see answers 404 ISSUE_NOT_FOUND before the Envoy listener is asked. A missing issue also answers 404 ISSUE_NOT_FOUND, but on a deployment with no private project, a full member removing as a person can reach the listener and receive 404 SUBSCRIBER_NOT_FOUND. For a project-scoped broker token, the project check instead returns 403 PROJECT_SCOPE for a missing issue or a project the token cannot access. The person scope permits removing another session's subscription; it does not grant access to the issue.",
	Handler: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: apiMoveServer}).unsubscribeIssueSession(arg0, arg1)
	},
	GoingExempt: core.GoingWriteNoToolYet,
	Successor:   core.SuccessorIs(http.MethodDelete, "/issues/{key}/subscribers/{session_id}"),
	WriteClass:  routing.ScopeProject,
	Shape:       core.RouteShape{Status: http.StatusAccepted, Response: conversationkit.UnsubscribeAnswer{}, Request: core.ActorInput{}, OptionalRequest: true},
})
