package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/hostedci"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPut, Pattern: "/ci/censuses/{id}", Caller: core.Caller{Kind: core.CallerHostedCI}, Versions: core.OnlyInternal,
		Internal: core.InternalAddress{Programs: []core.Program{core.HostedCI}},
		Sight:    core.SightDeployment,
		Description: "Open this job's census request {id} for the census of one workflow's dispatched runs, read its state again, or " +
			"close its census with the receipt. {id} is 32 lower-case hex digits that the job draws at random for each census it needs. " +
			"The body is version 1 and a scope of a lower-case owner/name repository, a workflow file under .github/workflows/, the " +
			"branch main and the event workflow_dispatch. Without receipt (absent or null), the first call records the request (201) and a later one " +
			"records nothing (200). Each answers the request's state: produce, with the census_id and the request_ids bound to it, where " +
			"this request was elected to capture the listing; pending while another request's census is open; complete, with the " +
			"published receipt; and unavailable, with a reason, for a census past its deadline or a request too old to bind. The first " +
			"call of a scope with no open census elects its producer and binds the scope's recent requests. With receipt, the complete " +
			"receipt of the census contract, version 1, the producer publishes it for the census that its request is bound to (201), and " +
			"the same receipt again, whatever its layout, is 200; both answer complete. A repeat counts once by the id, the job that " +
			"opened it and the scope, so the call needs no Idempotency-Key. The body is at most 8 MiB. " + hostedCIAdmissionText +
			" A scope outside the caller's grant's census list is 403 HOSTED_CI_CALLER_REFUSED naming the rule census, and a receipt " +
			"under a request that is not its census's producer, or that is bound to no census yet, is 403 naming the rule producer. An " +
			"id that another job's request holds, and a receipt under an id that no request of this job holds, is 404 " +
			"HOSTED_CI_CENSUS_NOT_FOUND. Another receipt is 409 HOSTED_CI_RECEIPT_CONFLICT, a receipt past the census's deadline is 410 " +
			"HOSTED_CI_CENSUS_EXPIRED, and a receipt that breaks the contract is 400 HOSTED_CI_RECEIPT_INVALID naming the first rule it " +
			"breaks. A field that breaks the contract, an id of another form, or the id of this job's request of another scope is 400 " +
			"HOSTED_CI_INPUT.",
		Handler: (&server{Server: s}).putHostedCICensus, Resource: "census", Kind: core.KindSingleton,
		Body:      core.RequestBody{Kind: core.BodyJSON, Type: hostedci.CensusRequest{}},
		BodyLimit: hostedCICensusLimit,
		Shape:     core.RouteShape{Status: http.StatusCreated, Response: hostedci.Answer{}, Also: []core.StatusBody{{Status: http.StatusOK, Body: hostedci.Answer{}}}},
		Scope:     core.ScopeDeployment, NoRequestKey: true, NoSession: true,
		IDs: &core.IdRoute{Opaque: true,
			Reason: "a census request id is 32 lower-case hex digits that the hosted job draws, not a Dispatch UUID with a prefix table"},
		NoCommand: "program-only:hosted-ci-jobs",
		Refusals: append([]apicode.Refusal{core.UndeclaredKeyRefusal, hostedCIInputRefusal, hostedCIRequestMissing,
			{Condition: apicode.HostedCIScopeUncounted, Code: apicode.HostedCICallerRefused},
			{Condition: apicode.HostedCINotProducer, Code: apicode.HostedCICallerRefused},
			{Condition: apicode.HostedCIReceiptDiffers, Code: apicode.HostedCIReceiptConflict},
			{Condition: apicode.HostedCICensusPastDeadline, Code: apicode.HostedCICensusExpired},
			{Condition: apicode.HostedCIReceiptBroken, Code: apicode.HostedCIReceiptInvalid},
		}, hostedCIAdmissionRefusals...),
	}
})
