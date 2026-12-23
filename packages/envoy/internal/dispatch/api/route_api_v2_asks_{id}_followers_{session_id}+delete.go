package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodDelete, Pattern: "/asks/{id}/followers/{session_id}", Auth: authAny, Versions: onlyV2,
		Sight: sightPath,
		Description: "Unfollow an ask. A session can remove itself; a credential with the person scope can remove a " +
			"session the person may reach. A bearer without the person scope names its session in actor. " +
			"An absent follower or inaccessible target answers 404 FOLLOWER_NOT_FOUND.",
		Handler:  s.unfollowAskV2,
		Resource: "followers", Kind: kindItem, Key: "{session_id}",
		Body:  requestBody{Kind: bodyJSON, Type: actorInput{}, Optional: true},
		Shape: routeShape{Status: http.StatusNoContent},
		Scope: scopeProject, ProjectOf: projectPathAsk, SessionPath: "session_id",
		IDs: v2AskIDs(),
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal, askMissingRefusal, followerSessionBlankRefusal, followOfAnotherSessionRefusal,
			envoyUnreachableRefusal, envoyRefillingRefusal,
			{Condition: apicode.SessionNotFollowing, Code: apicode.FollowerNotFound},
		},
	}
})
