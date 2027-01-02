package issues

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Going: goingapi.Declared{Row: "Unsubscribe a session from", Example: "unsubscribe the release session from FERRY-7"},

		Method: http.MethodDelete, Pattern: "/issues/{key}/subscribers/{session_id}", Caller: routing.Caller{Kind: routing.CallerSubscriptionRemover}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Description: "Ask a session's own program to end the session's subscription to an issue. A person asks it for any " +
			"session that they may see, at a browser or with a credential that holds the person scope; a session asks it for itself alone, " +
			"with a credential that proves the session and needs no scope. Every other credential is refused " +
			"with 403, before the Envoy listener is asked: ACTOR_SESSION_MISMATCH where it proves the session and actor " +
			"names another, else OAUTH_SCOPE_REQUIRED. A credential that holds the person scope, unlike a browser's sign-in, is also refused a session that the caller sees and that now acts for another person, and every Legion daemon's session, known or not, unless it proves that session (403 ACTOR_SESSION_MISMATCH). It is a request: one " +
			"subscription.remove_requested without pending: true is appended on the issue, the topics scoped to this " +
			"issue alone are then removed from the session's Envoy interests, and the answer is 202 with the write's " +
			"recipients in write_recipients, also " +
			"where Envoy does not take that change. The request stays open until the program reports it, which appends " +
			"subscription.removed with reported: true. Each call is a request of its own, also while another is open. " +
			"For a session with no open request on the issue: 409 NOT_REMOVABLE where only a broader topic matches, 404 " +
			"SUBSCRIBER_NOT_FOUND for a session that is not subscribed, 503 ENVOY_UNAVAILABLE. A session the caller may " +
			"not see is answered as one that is not subscribed, whatever it follows. 409 EARLIER_PAGE_REFUSED " +
			"for a page that names its build and not the capability unsubscribe-request. Each refusal writes nothing. " +
			"An issue that does not exist or whose project the caller cannot see answers 404 " +
			"ISSUE_NOT_FOUND, before the Envoy listener is asked. For a project-scoped broker token, the project " +
			"check instead returns 403 PROJECT_SCOPE for a missing issue or a project the token cannot access. " +
			"The person scope permits removing another session's subscription; it does not grant access to the issue.",
		Handler:  (&Server{Server: s}).unsubscribeIssueSessionV2,
		Resource: "subscribers", Kind: routing.KindItem, Key: "{session_id}",
		Body:  routing.RequestBody{Kind: routing.BodyJSON, Type: core.ActorInput{}, Optional: true},
		Shape: core.RouteShape{Status: http.StatusAccepted, Response: conversationkit.UnsubscribeAnswer{}},
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathIssue, SessionPath: "session_id",
		Refusals:    core.UnsubscribeRefusals(core.UndeclaredKeyRefusal, documentkit.IssueMissingRefusal, conversationkit.UnsubscribeUnprovenRefusal),
		RefusalForm: routing.RefusalProblem,
	}
})
