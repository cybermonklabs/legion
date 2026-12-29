package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		RefusalForm: RefusalProblem,
		Method:      http.MethodPost, Pattern: "/session-moves", Caller: callerRule{Kind: callerBoxSession}, Versions: onlyV2,
		Sight: sightOwn,
		Description: "Reserve the move of this session's own id onto the Sandbox a move staged for it, so the session watch " +
			"records that id on the Sandbox and the pod runs under it: asks, claims, subscriptions and messages stay with the id. " +
			"Only the session's own box sign-in token, which the secrets broker minted from its box's Google identity, may " +
			"reserve, and only while Envoy lists the session live, its current registration uses that token's key, and " +
			"registration_proof matches the proof Envoy returned to that registration. A missing or wrong proof, a pod's " +
			"token, or an empty DISPATCH_SESSION_MOVE_CONSUMERS list is 403 NOT_AUTHOR. Keep the list empty until " +
			"every Envoy listener that writes known-session records runs this build. The source session must register " +
			"through an upgraded listener before reserving a move. A reservation can be consumed once, within 15 minutes, " +
			"for that Sandbox uid alone. A session's live reservation is not replaced, and a Sandbox is reserved for one session.",
		Handler: s.createSessionMove, Resource: "session-moves", Kind: kindCollection,
		Body:  requestBody{Kind: bodyJSON, Type: sessionMoveReserveInput{}, Sensitive: true},
		Shape: routeShape{Status: http.StatusCreated, Response: sessionMoveAnswer{}},
		Scope: scopeSession, NoRequestKey: true, NoSession: true,
		NoCommand: "program-only:session-move",
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal, askInvalidRefusal, notAuthorRefusal, envoyUnreachableRefusal,
			{Condition: apicode.SessionMoveRegistrationNonPerson, Code: apicode.SessionMoveNonPerson},
			{Condition: apicode.JSONBodyNotJSON, Code: apicode.JSONContentType},
			{Condition: apicode.JSONBodyInvalid, Code: apicode.InvalidJSON},
			{Condition: apicode.JSONBodyTooLarge, Code: apicode.RequestTooLarge},
		},
	}
})
