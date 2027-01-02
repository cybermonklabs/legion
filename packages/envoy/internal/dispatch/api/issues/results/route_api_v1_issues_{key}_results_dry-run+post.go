package results

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:     http.MethodPost,
	Pattern:    "/api/v1/issues/{key}/results/dry-run",
	Caller:     routing.Caller{Kind: routing.CallerSignedIn},
	Sight:      routing.SightPath,
	OwnerRules: []ownerrule.Rule{store.OwnerJudgesChecks, store.OwnerWalksIssueTree, store.OwnerStoresPullRequestHeads},
	Description: "The dry run of a result's record: the record's body, refused as the record refuses it before it writes (400 RESULT_INPUT, 400 RESULT_CONTRADICTS, 400 UNKNOWN_CHECK, 409 CHECK_AMBIGUOUS, 409 CHECK_PROVED_BY_CI, 400 RESULT_COMMIT_UNKNOWN, 502 GITHUB_UNREADABLE, 400 NEGATIVE_CONTROL_REQUIRED), and otherwise answered {line}, the result line the record would answer, with nothing recorded and no event appended. " + checkkit.ResultLineText + " The dry run does not test the record's write-time guards for a closed issue, a screenshot, or a check reworded during the write. " +
		"A pass of a check of any when whose negative_control is absent, empty or whitespace alone is 400 NEGATIVE_CONTROL_REQUIRED, asked once the check is resolved, so after 400 UNKNOWN_CHECK; the record asks it again after 409 ISSUE_CLOSED." +
		"\n\n" +
		"dispatch result --dry-run sends the record body to this route. It uses the record's pre-write " +
		"refusals. On success it gives 200 {line} using the session's current role. It writes no result row " +
		"or event.\n\n" +
		"A versioned reference must name the check's current words. If it does but the block index " +
		"still holds different words after one retry, the dry run returns 409 BLOCK_INDEX_OWED.\n\n" +
		"Dry run has its own path. A server that does not serve it returns 404. Do not send an unknown flag " +
		"to the record route, which could ignore the flag and record the result.",
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).dryRunCheckResult(arg0, arg1)
	},
	GoingExempt:    "a dry run writes nothing; dispatch_result's record row is the write",
	Successor:      core.SuccessorIs(http.MethodPost, "/issues/{key}/results/dry-run"),
	WriteClass:     routing.ScopeProject,
	DelegationRead: true,
	Shape: core.RouteShape{
		Status: http.StatusOK, Response: checkResultDryRun{}, Request: checkkit.CheckResultInput{},
	},
})
