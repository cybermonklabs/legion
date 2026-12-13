package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/ci-verification", Auth: authAny,
		Read: readNoHistory,
		Description: "Read one pull-request head's CI verification stamp from the stream leader. " +
			"issue, owner, repo, number and sha are required: a visible issue, a GitHub repository, a positive " +
			"pull-request number and a 40-character lowercase hex head commit. The caller's current project " +
			"visibility must include the issue, whose effective repository (its own, its nearest ancestor's or " +
			"its project's default, under repository renames) must match owner/repo before any CI record is read. " +
			"The CI lookup preserves owner/repo spelling because record keys use GitHub's original case. " +
			"The response contains only verified_rev, the stored uint64 verification-request revision as an exact " +
			"base-10 string, and verified_stream, the stored int64 stream identity as an exact base-10 string. " +
			"A present unstamped record returns both as \"0\"; that is not a successful verification. " +
			"An invisible or missing issue, a repository mismatch or an absent head record is 404 NOT_FOUND. " +
			"An unavailable reader, failed visibility or repository resolution, failed CI read, malformed record, " +
			"wrong-head record or overflowed record is a failed read, never an absent or zero stamp; shared server error handling determines its response. " +
			"Read-only credentials can call this route; it writes no CI record or request and triggers no reconcile. " +
			"Use dispatch api --path '/api/v1/ci-verification?issue=CORE-1&owner=acme&repo=widgets&number=17&sha=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa'.",
		Handler:  s.getCIVerification,
		Resource: "ci-verification", Kind: kindSingleton,
		Query: ciVerificationQuery{},
		Shape: routeShape{Status: http.StatusOK, Response: ciVerificationResponse{}},
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal,
			{Condition: apicode.CIVerificationQueryInvalid, Code: apicode.InvalidQuery},
			{Condition: apicode.CIVerificationNotFound, Code: apicode.NotFound},
		},
	}
})
