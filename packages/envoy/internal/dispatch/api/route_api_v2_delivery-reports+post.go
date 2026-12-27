package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/listenerwire"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/delivery-reports", Auth: authAny, Versions: onlyV2,
		Sight: sightOpenOnly,
		Description: "An Envoy listener reports what it did with the stored frame of one delivery attempt. " +
			"Under a reason of its withheld counters, Dispatch records the attempt, and each repeat that rests on the frame, " +
			"as failed with that reason, and clears its envelope_id. A sent or duplicate outcome that comes later does not replace it. " +
			"Under btw_shown_as_comment, Dispatch sets shown_as_comment on them and changes no state. " +
			"Neither changes an attempt that has an answer. recorded is the number of attempts that the report changed: 0 for a repeat of a report. " +
			"Only a verified service-account token that an entry of DISPATCH_LISTENER_ACCOUNTS names reports: an unlisted service-account token is " +
			"401 UNAUTHORIZED here, and every other caller with a credential is 403 SERVICE_CALLER_REQUIRED (a restricted member 403 RESTRICTED_MEMBER). " +
			"The entry gives the listener's machine. session_id is the session that the frame was for: one that is not registered on that machine, " +
			"or did not replace the session that target names, is 403 NOT_AUTHOR. An unknown reason or an incomplete report is 400 INVALID_BODY, " +
			"and an attempt that the post does not have is 404 DELIVERY_NOT_FOUND. Dispatch answers 503 ENVOY_UNAVAILABLE where it cannot read the session from the listener; send the report again.",
		Handler: s.createDeliveryReport, Resource: "delivery-reports", Kind: kindCollection,
		Body:  requestBody{Kind: bodyJSON, Type: listenerwire.DeliveryReport{}},
		Shape: routeShape{Status: http.StatusOK, Response: listenerwire.DeliveryReportResponse{}},
		Scope: scopeSession, NoRequestKey: true, NoSession: true,
		NoCommand: "program-only:listener",
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal, deliveryReportRefusal, deliveryReporterRefusal, reportedSessionRefusal,
			deliveryMissingRefusal, envoyUnreachableRefusal,
		},
	}
})
