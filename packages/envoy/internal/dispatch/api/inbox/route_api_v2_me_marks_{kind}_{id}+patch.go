package inbox

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPatch, Pattern: "/me/marks/{kind}/{id}", Caller: core.CallerRule{Kind: core.CallerPersonForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightUntilPrivateForAPI,
		Description: "Write the caller's mark of one kind on one object, the fields the body names under that kind's " +
			"rules, and answer the mark. The body's fields are the path's kind's: " + markWriteText + " " +
			"Needs the person scope, which a project-scoped session's token does " +
			"not hold. A credential that proved a session, a token the secrets broker issued, writes the agent mark of " +
			"that session alone: an agent mark of another session is 403 SESSION_SCOPE. The target must exist: 404 " +
			"ISSUE_NOT_FOUND, ARTIFACT_NOT_FOUND, THREAD_NOT_FOUND, MESSAGE_NOT_FOUND or ASK_NOT_FOUND by kind; an " +
			"agent mark's session is not held to exist.",
		Going:    goingapi.Declared{Row: "Mark an item", Words: goingMarkWords, Arms: []goingapi.Arm{{Value: "agent", Example: "pin the deploy agent to my sidebar"}, {Value: "ask", Example: "snooze that ask until Monday"}, {Value: "document", Example: "mark the spec as read"}, {Value: "issue", Example: "mark WEB-4 as read"}, {Value: "message", Example: "dismiss that message thread from my Inbox"}, {Value: "thread", Example: "take this thread out of my Inbox"}}},
		Handler:  (&Server{Server: s}).patchMarkV2,
		Resource: "marks", Kind: core.KindItemForAPI, Key: "{kind}/{id}",
		Body: core.RequestBodyForAPI{Kind: core.BodyKindUnionForAPI, Arms: MarkArms},
		Shape: core.RouteShape{
			Status: http.StatusOK, Response: core.MarkV2{},
			Refusals: []core.RouteAnswer{{Status: http.StatusConflict, Body: markStaleV2{}}},
		},
		Scope:       core.ScopeSessionForAPI,
		IDs:         v2MarkIDs(),
		Refusals:    markWriteRefusals(),
		RefusalForm: core.RefusalProblem,
	}
})
