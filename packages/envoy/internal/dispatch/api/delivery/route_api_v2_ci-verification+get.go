package delivery

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/commitid"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/ci-verification", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI},
		Read:  core.ReadNoHistory,
		Sight: core.SightFilteredForAPI,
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
		Handler:  (&Server{Server: s}).getCIVerification,
		Resource: "ci-verification", Kind: core.KindSingletonForAPI,
		Query: ciVerificationQuery{},
		Shape: core.RouteShape{Status: http.StatusOK, Response: ciVerificationResponse{}},
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal,
			{Condition: apicode.CIVerificationQueryInvalid, Code: apicode.InvalidQuery},
			{Condition: apicode.CIVerificationNotFound, Code: apicode.NotFound},
		},
		RefusalForm: core.RefusalProblem,
	}
})
