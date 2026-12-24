package reviewresults

import (
	"net/http"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apiroute"
)

func CIVerificationRoute(handler http.HandlerFunc) apiroute.Row {
	return apiroute.Row{
		Method: http.MethodGet, Pattern: "/ci-verification", Auth: apiroute.AuthAny,
		Read:  apiroute.ReadNoHistory,
		Sight: apiroute.SightFiltered,
		Description: "Read one pull-request head's CI verification stamp from the listener's CI record bucket. " +
			"issue, owner, repo, number and sha are required: a visible issue, a GitHub repository, a positive " +
			"pull-request number and a head commit of " + commitid.Words + ". The caller's current project " +
			"visibility must include the issue, whose effective repository (its own, its nearest ancestor's or " +
			"its project's default) must match owner/repo before any CI record is read. " +
			"The match ignores case; the record is read under owner/repo as written, since record keys keep " +
			"GitHub's spelling, so another casing of the name answers 404. " +
			"The response contains only verified_rev, the stored uint64 verification-request revision as an exact " +
			"base-10 string, and verified_stream, the stored int64 stream identity as an exact base-10 string. " +
			"A present unstamped record returns both as \"0\"; that is not a successful verification. " +
			"An invisible or missing issue, a repository mismatch or an absent head record is 404 NOT_FOUND. " +
			"An unavailable reader, a failed visibility or repository read, a failed CI read, a malformed record, " +
			"a record of another head or an overflowed record is 500 INTERNAL, never an absent or zero stamp. " +
			"Read-only credentials can call this route; it writes no CI record or request and triggers no reconcile. " +
			"Use dispatch api --path '/api/v1/ci-verification?issue=CORE-1&owner=acme&repo=widgets&number=17&sha=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa'.",
		Handler:  handler,
		Resource: "ci-verification", Kind: apiroute.KindSingleton,
		Query: CIVerificationQuery{},
		Shape: apiroute.Shape{Status: http.StatusOK, Response: ciVerificationResponse{}},
		Refusals: []apicode.Refusal{
			{Condition: apicode.CIVerificationQueryInvalid, Code: apicode.InvalidQuery},
			{Condition: apicode.CIVerificationNotFound, Code: apicode.NotFound},
		},
	}
}
