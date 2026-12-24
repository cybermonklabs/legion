package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPut, Pattern: "/asks/{id}/followers/{session_id}", Auth: authAny, Versions: onlyV2,
		Sight: sightPath,
		Description: "Follow an ask. A session can follow itself; a credential with the person scope can add a session. " +
			"A bearer without the person scope names its session in actor. An existing follow does not change. " +
			"The response echoes session_id. For a known session the caller can see, since is the stored follow time. " +
			"For an unknown session or one the caller cannot see, since is the time of the request.",
		Handler:  s.followAskV2,
		Resource: "followers", Kind: kindItem, Key: "{session_id}",
		Body:  requestBody{Kind: bodyJSON, Type: actorInput{}, Optional: true},
		Shape: routeShape{Status: http.StatusOK, Response: model.AskFollower{}},
		Scope: scopeProject, ProjectOf: projectPathAsk, SessionPath: "session_id",
		IDs: v2AskIDs(),
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal, askMissingRefusal, followerSessionBlankRefusal, followerSessionTokenRefusal, followOfAnotherSessionRefusal,
		},
	}
})
