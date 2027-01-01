package checks

import (
	"net/http"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
)

var (
	resultsListBounds = core.ListBoundsForAPI{Default: 50, Max: core.MaxListLimitForAPI, Counts: true}
	resultsListShape  = core.RouteShape{Status: http.StatusOK, Response: resultsV2{}}
)

const issueResultsText = "The stored results of the checks of an issue's Verification document, one row for each, newest first: by the " +
	"time a result was stored, then by id. issue=<key> is required. It lists the results recorded from any issue " +
	"against those checks, less those of an issue that the caller does not see, and total counts just what it lists, " +
	"page or not. check=<block id> keeps the results of one check, and commit=<" + commitid.Words + "> those at one " +
	"commit; an empty check and a commit of another form are 400 INVALID_QUERY. kind=check says what the list holds " +
	"now and changes nothing; another kind is 400 INVALID_QUERY. " +
	"Each row says who recorded the result (actor, session and role), retracted where it was taken back, " +
	"supersession where it replaced an earlier result, and superseded_by, the id of the newest result that replaced " +
	"it and was not taken back. supersession and superseded_by are left out where they would name a result of an " +
	"issue that the caller does not see. " +
	"The list holds the results of a check that the document no longer holds, which GET /api/v2/issues/{key}/checks " +
	"leaves out, so its total can be larger than the number of results there. It does not hold a result that Dispatch " +
	"derives from a CI run as it reads (ci-run:<id>), which no record stores: a check carries that one. " +
	"include=standing adds what the document, GitHub and the issue's workflow say now, by the rules and with the " +
	"answers of GET /api/v2/issues/{key}/checks: commit_stands, check_words_moved, not_counted where the result " +
	"counts for nothing, and check_removed. check_removed true is a result of a check that the document no longer " +
	"holds, which carries none of the others. It compares the rows of the page and no others; without it the read " +
	"asks GitHub nothing. " +
	"limit is 0 to 200 (default 50), and limit=0 answers total alone. An issue with no Verification document has no " +
	"results. A caller that sent Dispatch-Trees: 1 is also given each row's observed_tree, the tree its observed text " +
	"is shown as. 404 ISSUE_NOT_FOUND for an issue that does not exist or that the caller does not see."

const issueResultsAtACut = "At a cut the list holds the results stored by then, each with the retraction and the replacement recorded by " +
	"then. include=standing is 400 " + contracts.DispatchAsOfNotServed + " at a cut, because where a result stands is a read of the present."

func issueResultsRefusals() []apicode.Refusal {
	return core.DocumentRefusals(core.SelectedPlanRefusals(core.UndeclaredKeyRefusal, core.LimitRefusal, documentkit.IssueMissingRefusal, core.FormNotServedAtACutRefusal,
		apicode.Refusal{Condition: apicode.ResultsFilterInvalid, Code: apicode.InvalidQuery})...)
}

func issueResultsRow(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/results", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightPathForAPI,
		Read: core.ReadEntry{Writes: core.ReadWritesNothingForAPI, AsOf: core.AsOfAnswersForAPI, AtACut: issueResultsAtACut,
			WriteNote: checkkit.IssueResultsWriteNote},
		Description: issueResultsText,
		Handler:     (&Server{Server: s}).listIssueResultsV2,
		Resource:    "results", Kind: core.KindCollectionForAPI, Key: "{id}",
		Query:        issueResultsV2Query{},
		Shape:        resultsListShape,
		AbsentFields: []asof.AbsentField{},
		List:         resultsListBounds,
		Refusals:     issueResultsRefusals(),
		RefusalForm:  core.RefusalProblem,
	}
}

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	entry := issueResultsRow(s)
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/results", Versions: core.OnlyV2ForAPI,
		Cases:       core.Cases{"issue": {Entry: entry, Path: map[string]string{"key": "issue"}}},
		Description: entry.Description,
		Resource:    entry.Resource, Kind: entry.Kind, Key: entry.Key,
		Query:       resultsV2Query{},
		Shape:       entry.Shape,
		List:        entry.List,
		Refusals:    entry.Refusals,
		RefusalForm: entry.RefusalForm,
	}
})
