package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/hostedci"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/ci/facts", Caller: core.Caller{Kind: core.CallerHostedCI}, Versions: core.OnlyInternal,
		Internal: core.InternalAddress{Programs: []core.Program{core.HostedCI}},
		Sight:    core.SightDeployment,
		Description: "Read the stored outcome of one workflow run attempt, or of one job of it, as Dispatch's CI intake stored it " +
			"from the CI copy stream: terminal only for a completed state of that exact run, attempt and job, inside the copy's " +
			"coverage, with no conflict, no mismatch and no newer attempt; pending while it may still complete; and unknown, with a " +
			"reason, for anything the copy's coverage cannot vouch for. wait_seconds, 0 to 10, reads again every 200 ms until the " +
			"answer is terminal or the wait ends. " +
			"Dispatch reads no GitHub API for it. " + hostedCIAdmissionText + " A repository the caller's grant does not read is " +
			"403 HOSTED_CI_CALLER_REFUSED naming the rule read, and one whose copy this deployment cannot vouch for (no run the CI intake " +
			"stored names it in exactly that lower case) is 409 HOSTED_CI_NOT_SERVED. " +
			"A field that breaks the contract is 400 HOSTED_CI_INPUT. It reads and writes nothing else, so a repeat reads again.",
		Handler: (&server{Server: s}).postHostedCIFacts, Resource: "facts", Kind: core.KindCollection,
		Body:  core.RequestBody{Kind: core.BodyJSON, Type: hostedci.FactsRequest{}},
		Shape: core.RouteShape{Status: http.StatusOK, Response: hostedci.Facts{}},
		Scope: core.ScopeNoWrite, NoRequestKey: true, NoSession: true,
		NoCommand: "program-only:hosted-ci-jobs",
		Refusals: append([]apicode.Refusal{core.UndeclaredKeyRefusal, hostedCIInputRefusal,
			{Condition: apicode.HostedCIRepositoryUnread, Code: apicode.HostedCICallerRefused},
			{Condition: apicode.HostedCIRepositoryUnserved, Code: apicode.HostedCINotServed},
		}, hostedCIAdmissionRefusals...),
	}
})
