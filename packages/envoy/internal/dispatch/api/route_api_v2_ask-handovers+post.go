package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/ask-handovers", Auth: authAny, Versions: onlyV2,
		Description: "Authorize one live session's open asks to keep their author-only operations after a move. " +
			"The source's broker token identifies the author. The request names the destination's session and Sandbox UID. " +
			"Dispatch returns a single-use nonce, valid for 15 minutes. Keep it out of logs and transcripts.",
		Handler: s.createAskHandover, Resource: "ask-handovers", Kind: kindCollection,
		Body:  requestBody{Kind: bodyJSON, Type: askHandoverInput{}},
		Shape: routeShape{Status: http.StatusCreated, Response: askHandoverAnswer{}},
		Scope: scopeSession, AnswerHoldsSecret: true,
		NoCommand: "program-only:session-move",
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, askInvalidRefusal, notAuthorRefusal, envoyUnreachableRefusal},
	}
})
