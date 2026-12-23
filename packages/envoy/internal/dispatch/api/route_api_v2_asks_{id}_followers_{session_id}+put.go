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
		Description: "Follow an ask. A session can follow itself; a credential with the person scope can add a session " +
			"the person may reach. A bearer without the person scope names its session in actor. " +
			"An inaccessible target answers 404 TARGET_NOT_FOUND. Returns the follower, without changing an existing follow.",
		Handler:  s.followAskV2,
		Resource: "followers", Kind: kindItem, Key: "{session_id}",
		Body:  requestBody{Kind: bodyJSON, Type: actorInput{}, Optional: true},
		Shape: routeShape{Status: http.StatusOK, Response: model.AskFollower{}},
		Scope: scopeProject, ProjectOf: projectPathAsk, SessionPath: "session_id",
		IDs: v2AskIDs(),
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, askMissingRefusal, followerSessionBlankRefusal,
			followOfAnotherSessionRefusal, targetMissingRefusal, envoyUnreachableRefusal, envoyRefillingRefusal},
	}
})
