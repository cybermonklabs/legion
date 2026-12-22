package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/session-moves", Auth: authAny, Versions: onlyV2,
		Description: "Reserve the move of this session's own id onto the Sandbox a move staged for it, so the session watch " +
			"records that id on the Sandbox and the pod runs under it: asks, claims, subscriptions and messages stay with the id. " +
			"Only the session's own box sign-in token, which the secrets broker minted from its box's Google identity, may " +
			"reserve, and only while Envoy lists the session live; a pod's token is 403 NOT_AUTHOR. The reservation can be " +
			"consumed once, within 15 minutes, for that Sandbox uid alone. A session's live reservation is not replaced, and " +
			"a Sandbox is reserved for one session.",
		Handler: s.createSessionMove, Resource: "session-moves", Kind: kindCollection,
		Body:  requestBody{Kind: bodyJSON, Type: sessionMoveInput{}},
		Shape: routeShape{Status: http.StatusCreated, Response: sessionMoveAnswer{}},
		Scope: scopeSession, NoRequestKey: true, NoSession: true,
		NoCommand: "program-only:session-move",
		Refusals:  []apicode.Refusal{undeclaredKeyRefusal, askInvalidRefusal, notAuthorRefusal, envoyUnreachableRefusal},
	}
})
