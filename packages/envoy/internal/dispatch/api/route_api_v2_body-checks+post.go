package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/body-checks", Auth: authAny, Versions: onlyV2,
		Sight: sightDeployment,
		Description: "Check {body} before recording a delayed comment or message. Writes nothing and reads no row. " +
			"Answers 200 {} when itemblocks.Check accepts the body, including an empty body; otherwise answers " +
			"the same 400 CAP_EXCEEDED or DECISION_BLOCK_IN_BODY, with the same wording and field name body, " +
			"as the comment and message routes. A missing body asks about the empty body. A server without " +
			"this route answers 404 NO_ROUTE; that is no successful check.",
		Handler: s.postBodyCheck, Resource: "body-checks", Kind: kindComputation,
		Body:     requestBody{Kind: bodyJSON, Type: bodyCheckInput{}},
		Shape:    routeShape{Status: http.StatusOK, Response: bodyCheckAnswer{}},
		Scope:    scopeNoWrite,
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, valuePastBoundRefusal, bodyDecisionBlockRefusal},
	}
})
