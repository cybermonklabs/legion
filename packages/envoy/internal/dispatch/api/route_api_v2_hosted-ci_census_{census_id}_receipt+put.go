package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPut, Pattern: "/hosted-ci/census/{census_id}/receipt", Caller: core.Caller{Kind: core.CallerHostedCI}, Versions: core.OnlyV2,
		Sight: core.SightDeployment,
		Description: "Publish the census's receipt, as its producer: ?request_id= names the producer's own request, and the body is the " +
			"complete receipt of the census contract, version 1, up to 8 MiB. Dispatch checks it against the census's id, scope and " +
			"bound requests and stores it; every member's read then answers it. The first publication is 201 and the same receipt " +
			"sent again is 200, whatever its layout, so a repeat is harmless and needs no Idempotency-Key; another receipt is 409 " +
			"HOSTED_CI_RECEIPT_CONFLICT. " + hostedCIAdmissionText + " A caller or request that is not the census's producer is 403 " +
			"HOSTED_CI_CALLER_REFUSED naming the rule producer; a census Dispatch does not hold is 404 HOSTED_CI_CENSUS_NOT_FOUND; one " +
			"past its deadline is 410 HOSTED_CI_CENSUS_EXPIRED; and a receipt that breaks the contract is 400 HOSTED_CI_RECEIPT_INVALID " +
			"naming the first rule it breaks.",
		Handler: (&server{Server: s}).putHostedCIReceipt, Resource: "receipt", Kind: core.KindSingleton,
		Query:     hostedCIReceiptQuery{},
		Body:      core.RequestBody{Kind: core.BodyBytes, Opaque: "the census receipt, version 1, as the census contract states it; Dispatch validates it (hostedci.ValidateReceipt) and keeps it as sent"},
		BodyLimit: hostedCIReceiptLimit,
		Shape:     core.RouteShape{Status: http.StatusCreated, Response: hostedCIPublished{}, Also: []core.StatusBody{{Status: http.StatusOK, Body: hostedCIPublished{}}}},
		Scope:     core.ScopeDeployment, NoRequestKey: true, NoSession: true,
		NoCommand: "program-only:hosted-ci-jobs",
		Refusals: append([]apicode.Refusal{core.UndeclaredKeyRefusal,
			{Condition: apicode.HostedCINotProducer, Code: apicode.HostedCICallerRefused},
			{Condition: apicode.HostedCICensusMissing, Code: apicode.HostedCICensusNotFound},
			{Condition: apicode.HostedCIReceiptDiffers, Code: apicode.HostedCIReceiptConflict},
			{Condition: apicode.HostedCICensusPastDeadline, Code: apicode.HostedCICensusExpired},
			{Condition: apicode.HostedCIReceiptBroken, Code: apicode.HostedCIReceiptInvalid},
			{Condition: apicode.JSONBodyNotJSON, Code: apicode.JSONContentType},
			{Condition: apicode.JSONBodyTooLarge, Code: apicode.RequestTooLarge},
			{Condition: apicode.HostedCIReceiptUnreadable, Code: apicode.RequestBodyUnreadable},
		}, hostedCIAdmissionRefusals...),
	}
})
