package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodDelete, Pattern: "/asks/{id}/followers/{session_id}", Caller: routing.Caller{Kind: routing.CallerFollower}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Description: "Unfollow an ask: a session's own credential for itself, and a credential holding the person scope for " +
			"any session; a bearer that holds no person scope names its session in actor, and acting on another session is " +
			"403 FOLLOWER_FORBIDDEN. 204; 404 FOLLOWER_NOT_FOUND for a session that does not follow it, 404 ASK_NOT_FOUND, once the follower rule admits the caller.",
		Handler:  (&server{Server: s}).unfollowAskV2,
		Resource: "followers", Kind: routing.KindItem, Key: "{session_id}",
		Body:  routing.RequestBody{Kind: routing.BodyJSON, Type: core.ActorInput{}, Optional: true},
		Shape: core.RouteShape{Status: http.StatusNoContent},
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathAsk, SessionPath: "session_id",
		IDs: v2AskIDs(),
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.AskMissingRefusal, followerSessionBlankRefusal, followOfAnotherSessionRefusal,
			{Condition: apicode.SessionNotFollowing, Code: apicode.FollowerNotFound},
		},
	}
})
