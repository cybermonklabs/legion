package inbox

import (
	"net/http"

	markops "github.com/sjawhar/envoy/dispatchops/marks"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPatch, Pattern: "/me/marks/{kind}/{id}", Caller: routing.Caller{Kind: routing.CallerPerson}, Versions: routing.OnlyV2,
		Sight: routing.SightOpenOnly,
		Description: "Write the caller's mark of one kind on one object, the fields the body names under that kind's " +
			"rules, and answer the mark. The body's fields are the path's kind's: " +
			markops.WriteText + " A field of the wrong JSON type is 400 INVALID_JSON. " +
			"Needs the person scope, which a project-scoped session's token does " +
			"not hold. A credential that proved a session, a token the secrets broker issued, writes the agent mark of " +
			"that session alone: an agent mark of another session is 403 SESSION_SCOPE. The target must exist: 404 " +
			"ISSUE_NOT_FOUND, ARTIFACT_NOT_FOUND, THREAD_NOT_FOUND, MESSAGE_NOT_FOUND or ASK_NOT_FOUND by kind; an " +
			"agent mark's session is not held to exist.",
		Handler:  (&Server{Server: s}).patchMarkV2,
		Resource: "marks", Kind: routing.KindItem, Key: "{kind}/{id}",
		Body: routing.RequestBody{Kind: routing.BodyKindUnion, Arms: markops.Arms},
		Shape: core.RouteShape{
			Status: http.StatusOK, Response: markops.MarkV2{},
			Refusals: []routing.StatusBody{{Status: http.StatusConflict, Body: markops.MarkStaleV2{}}},
		},
		Scope:    routing.ScopeSession,
		IDs:      v2MarkIDs(),
		Refusals: append(markops.WriteRefusals(), markKindUnknownRefusal),
	}
})
