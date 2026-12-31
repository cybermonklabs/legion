package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/hostedci"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/hosted-ci/census/requests/{request_id}", Caller: core.Caller{Kind: core.CallerHostedCI}, Versions: core.OnlyV2,
		Sight: core.SightDeployment,
		Description: "Read a census request this job registered: produce, with the census_id and the request_ids bound to it, where " +
			"this request was chosen to capture the listing; pending while another request's census is open; complete, with the " +
			"published receipt, once the producer published it; and unavailable, with a reason, for a census past its deadline or a " +
			"registration too old to bind. The first read of a scope with no open census elects its producer and binds the scope's " +
			"recent requests. " + hostedCIAdmissionText + " A request id no request of this job holds, another job's included, is " +
			"404 HOSTED_CI_CENSUS_NOT_FOUND.",
		Handler: (&server{Server: s}).getHostedCICensusRequest, Resource: "census request", Kind: core.KindSingleton,
		Read: core.Read{Writes: core.ReadWritesState, AsOf: core.AsOfNoHistory,
			WriteNote: "The first read of a request whose scope has no open census elects it producer: one statement inserts the census " +
				"into hosted_ci_censuses and binds the scope's unbound requests registered within the census window to it " +
				"(hostedci.ReadRequest). A later read writes nothing."},
		Shape: core.RouteShape{Status: http.StatusOK, Response: hostedci.Answer{},
			NoETag: "A census request's state moves as its census is elected, published or expires, and each read may elect it."},
		NoCommand: "program-only:hosted-ci-jobs",
		Refusals:  append([]apicode.Refusal{core.UndeclaredKeyRefusal, hostedCIRequestMissing}, hostedCIAdmissionRefusals...),
	}
})
