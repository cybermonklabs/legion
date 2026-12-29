package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var routeDeleteAsksIdFollowersSessionId = declareRow(func(s *server) routeRow {
	return routeRow{
		OwnerRules: []store.OwnerRule{store.OwnerStatesDerivedGraph},
		Method:     http.MethodDelete, Pattern: "/asks/{id}/followers/{session_id}", Caller: callerRule{Kind: callerFollower}, Versions: onlyV2,
		Sight: sightPath,
		Description: "Unfollow an ask: a session's own credential for itself, and a credential holding the person scope for " +
			"any session; a bearer that holds no person scope names its session in actor, and acting on another session is " +
			"403 FOLLOWER_FORBIDDEN. 204; 404 FOLLOWER_NOT_FOUND, with no change, for a session that does not follow it. " +
			askFollowerRemoveScope + " 404 ASK_NOT_FOUND, once the follower rule admits the caller.",
		Handler:  s.unfollowAskV2,
		Resource: "followers", Kind: kindItem, Key: "{session_id}",
		Body:  requestBody{Kind: bodyJSON, Type: actorInput{}, Optional: true},
		Shape: routeShape{Status: http.StatusNoContent},
		Scope: scopeProject, ProjectOf: projectPathAsk, SessionPath: "session_id",
		IDs: v2AskIDs(),
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal, askMissingRefusal, followerSessionBlankRefusal, followOfAnotherSessionRefusal,
			{Condition: apicode.SessionNotFollowing, Code: apicode.FollowerNotFound},
			{Condition: apicode.FollowerSessionUnseen, Code: apicode.FollowerNotFound},
		},
	}
})
