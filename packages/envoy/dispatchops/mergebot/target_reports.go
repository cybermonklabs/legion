package mergebot

import (
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/dispatchwire"
	wire "github.com/sjawhar/envoy/dispatchwire/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
	"github.com/sjawhar/envoy/internal/dispatch/platform/resource"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// TargetReportPaging pages the report batches of a commit by their staging and its push. The server reads
// the batches whole and sorts them itself.
var TargetReportPaging = resource.PagedBy(keyset.Order{Name: "push", Fixed: true, Columns: []keyset.Column{
	{SQL: "staging", Type: keyset.UUID}, {SQL: "push", Type: keyset.Integer},
}})

var TargetReports = routing.Declare(Operations, routing.Operation[TargetReportsInput, TargetReportsAnswer]{
	Huma: huma.Operation{
		Method: http.MethodGet,
		Path:   "/merge-bot/target-reports",
		Description: "The complete target report batches of the build-service runs that Dispatch accepted at a staging commit of repo (owner/name), by staging and push. " +
			"Each batch names its run, as the staging and the number of its push, and holds the test results, the selection and the member heads. " +
			"A commit with no complete accepted batch answers an empty list. " +
			"Where a batch holds a pull request that an issue of a project the viewer cannot see holds or links, or whose title, branch or rank names one, its targets, test case names, failures and selected targets are empty; its run, commit, results and members stay. " +
			"A malformed repo or commit returns 400 INVALID_REPOSITORY or INVALID_QUERY. " +
			"A request without one of them, or with one of them twice, returns 400 INVALID_INPUT. " +
			"A Dispatch without merge bot records returns 404 FEATURE_OFF.",
	},
	Policy: recordList("target-reports", TargetReportPaging, routing.Policy{
		Caller: signedIn, Sight: routing.SightOpenOnly, Read: noHistory,
		Internal: routing.InternalAddress{Programs: []routing.Program{routing.MergeBotCheck}},
		Refusals: []apicode.Refusal{valueInvalid, repositoryInvalid, {Condition: apicode.MergeBotCommitInvalid, Code: apicode.InvalidQuery}, unconfigured},
	}),
	Answers: routing.AnswerForm{Also: []routing.StatusBody{{Status: http.StatusNotFound}}},
})

type TargetReportsInput struct {
	routing.Chain
	resource.TokenPage
	Repo   string `query:"repo" required:"true" doc:"The repository as owner/name, read in lower case."`
	Commit string `query:"commit" required:"true" doc:"The full id of the staging commit."`
}

type TargetReportsAnswer struct {
	Body dispatchwire.List[wire.BuildTargetReportBatch]
}
