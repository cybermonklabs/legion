package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/ask-handovers/redeem", Auth: authAny, Versions: onlyV2,
		Description: "Redeem a move's nonce as the destination session, with its broker credential for the named Sandbox. " +
			"The token must name the same person as the source. The nonce cannot grant any operation other than editing " +
			"an open question or resolving or retracting an open approval request.",
		Handler: s.redeemAskHandover, Resource: "redeem", Kind: kindCollection,
		Body:  requestBody{Kind: bodyJSON, Type: redeemAskHandoverInput{}},
		Shape: routeShape{Status: http.StatusNoContent}, Scope: scopeSession,
		NoCommand: "program-only:session-move",
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, askInvalidRefusal, notAuthorRefusal},
	}
})
