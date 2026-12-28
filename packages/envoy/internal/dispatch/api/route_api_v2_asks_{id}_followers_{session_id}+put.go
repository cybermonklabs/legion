package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		OwnerRules: []store.OwnerRule{store.OwnerStatesDerivedGraph},
		Method:     http.MethodPut, Pattern: "/asks/{id}/followers/{session_id}", Caller: callerRule{Kind: callerFollower}, Versions: onlyV2,
		Sight: sightPath,
		Description: "Follow an ask, so its answer, edits, resolution and replies reach the session: a session's own " +
			"credential for itself, and a credential holding the person scope for any session; a bearer that holds no " +
			"person scope names its session in actor, and acting on another session is 403 FOLLOWER_FORBIDDEN. Answers 200 " +
			"the follower; following a visible session that already follows answers the same and writes " +
			"nothing. " + followerAddScope + " A repeat under its Idempotency-Key answers the first follower only while " +
			"the caller could add that session anew, and otherwise as a new follow does. 404 ASK_NOT_FOUND, once the follower rule admits the caller.",
		Handler:               s.followAskV2,
		AuthorizeStoredAnswer: s.authorizeStoredFollow,
		Resource:              "followers", Kind: kindItem, Key: "{session_id}",
		Body:  requestBody{Kind: bodyJSON, Type: actorInput{}, Optional: true},
		Shape: routeShape{Status: http.StatusOK, Response: model.AskFollower{}},
		Scope: scopeProject, ProjectOf: projectPathAsk, SessionPath: "session_id",
		IDs: v2AskIDs(),
		Refusals: envoyListenerRefusals(
			undeclaredKeyRefusal, askMissingRefusal, followerSessionBlankRefusal, followerSessionTokenRefusal, followerSessionUnseenRefusal, followOfAnotherSessionRefusal,
			sessionOutsideProjectRefusal,
		),
	}
})
