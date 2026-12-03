package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodPost,
	Pattern:     "/api/v1/issues/{key}/results/dry-run",
	Caller:      callerRule{Kind: callerSignedIn},
	OwnerRules:  []store.OwnerRule{store.OwnerActorFacts, store.OwnerBareKeyExistence, store.OwnerCitedTuples, store.OwnerIssueAncestors, store.OwnerLookupIssueLinksAtURL, store.OwnerLookupPullRequestHeadOf, store.OwnerLookupPullRequestHeadsAtCommit, store.OwnerLookupPullRequestHeadsMergedFrom, store.OwnerProjectOf, store.OwnerReferenceRows, store.OwnerSessionProject},
	Description: "The dry run of a result's record: the record's body, refused as the record refuses it before it writes (400 RESULT_INPUT, 400 RESULT_CONTRADICTS, 400 UNKNOWN_CHECK, 409 CHECK_AMBIGUOUS, 409 CHECK_PROVED_BY_CI, 400 RESULT_COMMIT_UNKNOWN, 502 GITHUB_UNREADABLE), and otherwise answered {line}, the pull-request body line the record would answer, with nothing recorded and no event appended. A closed issue, a screenshot and a check reworded while the record writes are refused by the record alone.",
	Handler:     (*server).dryRunCheckResult,
	Successor:   successorIs(http.MethodPost, "/issues/{key}/results/dry-run"),
	WriteClass:  scopeProject,
	Shape: routeShape{
		Status: http.StatusOK, Response: checkResultDryRun{}, Request: checkResultInput{},
	},
})
