package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodDelete, Pattern: "/asks/{id}/followers/{session_id}", Caller: core.CallerRule{Kind: core.CallerFollowerForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightPathForAPI,
		Description: "Unfollow an ask: a session's own credential for itself, and a credential holding the person scope for " +
			"any session, though a token, unlike a browser's sign-in, is refused one a secrets-broker token proved last " +
			"for another person (403 ACTOR_SESSION_MISMATCH); " +
			"a bearer that holds no person scope names its session in actor, and acting on another session is " +
			"403 FOLLOWER_FORBIDDEN. 204; 404 FOLLOWER_NOT_FOUND for a session that does not follow it, 404 ASK_NOT_FOUND, once the follower rule admits the caller.",
		Going: goingapi.Declared{Row: "Stop an agent session following", Words: goingFollowWords, Example: "stop the reviewer agent from following this ask"},
		Handler: func(w http.ResponseWriter, r *http.Request) {
			(&server{Server: s}).askRoutes().UnfollowV2(w, r, core.V2Body[core.ActorInput](r).Actor)
		},
		Resource: "followers", Kind: core.KindItemForAPI, Key: "{session_id}",
		Body:  core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: core.ActorInput{}, Optional: true},
		Shape: core.RouteShape{Status: http.StatusNoContent},
		Scope: core.ScopeProjectForAPI, ProjectOf: core.ProjectPathAskForAPI, SessionPath: "session_id",
		IDs: v2AskIDs(),
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.OwnerBusyRefusal, core.AskMissingRefusal, followerSessionBlankRefusal, followOfAnotherSessionRefusal,
			{Condition: apicode.SessionNotFollowing, Code: apicode.FollowerNotFound},
		},
		RefusalForm: core.RefusalProblem,
	}
})
