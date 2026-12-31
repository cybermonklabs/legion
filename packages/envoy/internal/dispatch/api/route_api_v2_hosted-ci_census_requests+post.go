package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/hostedci"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/hosted-ci/census/requests", Caller: core.Caller{Kind: core.CallerHostedCI}, Versions: core.OnlyV2,
		Sight: core.SightDeployment,
		Description: "Register the calling job for the census of one workflow's dispatched runs: version 1 and a scope of a lower-case " +
			"owner/name repository, a workflow file under .github/workflows/, the branch main and the event workflow_dispatch. " +
			"It answers 201 with a new opaque request_id, which only this job reads (GET /api/v2/hosted-ci/census/requests/{request_id}). " +
			"A repeat registers another request, which binds to the same census as any other request of the scope, so it needs no " +
			"Idempotency-Key. " + hostedCIAdmissionText + " A scope outside the caller's grant's census list is 403 " +
			"HOSTED_CI_CALLER_REFUSED naming the rule census, and a field that breaks the contract is 400 HOSTED_CI_INPUT.",
		Handler: (&server{Server: s}).postHostedCICensusRequest, Resource: "census request", Kind: core.KindCollection,
		Body:  core.RequestBody{Kind: core.BodyJSON, Type: hostedci.CensusRequest{}},
		Shape: core.RouteShape{Status: http.StatusCreated, Response: hostedCIRegistered{}},
		Scope: core.ScopeDeployment, NoRequestKey: true, NoSession: true,
		NoCommand: "program-only:hosted-ci-jobs",
		Refusals: append([]apicode.Refusal{core.UndeclaredKeyRefusal, hostedCIInputRefusal,
			{Condition: apicode.HostedCIScopeUncounted, Code: apicode.HostedCICallerRefused},
		}, hostedCIAdmissionRefusals...),
	}
})
