package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/verification", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight:    core.SightOpenOnlyForAPI,
		Resource: "verification", Kind: core.KindReportForAPI, Read: core.ReadNoHistory,
		Description: "Dispatch verification's decision for the pull request number of repo (owner/name, read in lower case) at the head Dispatch stores for it. " +
			"The pull request's issue is the one its stored head row names, else the least issue key that links it from another repository. " +
			"The answer gives repo, number, head, issue, revision (0: a decision made for this read and stored nowhere), pass and legion_pr. " +
			"counted lists each record the decision counted, with its kind, id, commit, source and detail: a check's result with its recording session, role or CI job; " +
			"an attestation record with its task, step and session; the acceptance step record with its writer and the session it acted through; and, on a Legion pull request, the open design gate. " +
			"A check result an agent recorded at the head as carried from an earlier commit names that commit in carried.from. " +
			"missing lists each item the decision found missing, with its kind and a detail that names it. pass is true when missing is empty. " +
			"A record at another commit than the head counts nothing. " +
			"To a caller who cannot see the issue's project, issue is null, and each counted or missing item gives its kind alone, and a counted item its commit; " +
			"a decision that fails to read answers that caller 500 INTERNAL and no detail. " +
			"A repo that is not owner/name returns 400 INVALID_REPOSITORY, and a number below 1 or above 2147483647 returns 400 INVALID_QUERY. " +
			"Then, while DISPATCH_VERIFICATION is off, the route returns 404 FEATURE_OFF and reads no pull request, check or workflow record. " +
			"A pull request with no open or merged stored head, or that no issue owns, returns 404 NOT_FOUND. " +
			"The stored head row, open or merged, places the pull request among its issue's heads for the check read, with no merge bot claim filter. " +
			"Its check read is read-only, as a read-only credential's results read is: it refreshes no stored head. " +
			"It reads Dispatch's stored records, and asks GitHub only where the check read needs a fact they lack, such as when a merged pull request merged.",
		Handler:  (&server{Server: s}).getVerification,
		Query:    verificationQuery{},
		Shape:    core.RouteShape{Status: http.StatusOK, Response: verificationV2{}, Also: []core.RouteAnswer{{Status: http.StatusNotFound}}},
		Refusals: verificationRefusals,
	}
})
