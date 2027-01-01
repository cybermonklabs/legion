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
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var issueResultsOrders = []keyset.Order{checkkit.ResultsByCreation}

const issueResultsText = "The stored results of the checks of an issue's Verification document, one row for each. " +
	"issue=<key> is required. It lists the results recorded from any issue " +
	"against those checks, less those of an issue that the caller does not see, and total counts just what it lists, " +
	"page or not. check=<block id> keeps the results of one check, and commit=<" + commitid.Words + "> those at one " +
	"commit; an empty check and a commit of another form are 400 INVALID_INPUT. " +
	"Each row says who recorded the result (actor, session and role), retracted where it was taken back, " +
	"supersession where it replaced an earlier result, and superseded_by, the id of the newest result that replaced " +
	"it and was not taken back. supersession and superseded_by are left out where they would name a result of an " +
	"issue that the caller does not see. " +
	"The list holds the results of a check that the document no longer holds, which GET /api/v2/issues/{key}/checks " +
	"leaves out, so its total can be larger than the number of results there. It does not hold a result that Dispatch " +
	"derives from a CI run as it reads (ci-run:<id>), which no record stores: a check carries that one. " +
	"include=standing adds what the document, GitHub and the issue's workflow say now, by the rules of GET " +
	"/api/v2/issues/{key}/checks: commit_stands, check_words_moved, not_counted where the result " +
	"counts for nothing, and check_removed. check_removed true is a result of a check that the document no longer " +
	"holds, which carries none of the others. It compares the rows of the page and no others; without it the read " +
	"asks GitHub nothing. " +
	"sort=-created_at (the default, newest first) or created_at: by the time a result was stored, then by id. " +
	"limit is 0 to 200 (default 50), and limit=0 answers total alone. next is the address of the next page, to be " +
	"sent as it stands, and null on the last one; its page_token holds the place of the page's last row, so a result " +
	"stored between two pages moves no row from one to the other. An issue with no Verification document has no " +
	"results. A caller that sent Dispatch-Trees: 1 is also given each row's observed_tree, the tree its observed text " +
	"is shown as. 404 ISSUE_NOT_FOUND for an issue that does not exist or that the caller does not see."

const issueResultsAtACut = "At a cut the list holds the results stored by then, each with the retraction and the replacement recorded by " +
	"then. include=standing is 400 " + contracts.DispatchAsOfNotServed + " at a cut, because where a result stands is a read of the present."

func issueResultsRow(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/results", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight:       routing.SightPath,
		Read:        core.AnswersAtACut(core.ReadNoHistoryNoted(checkkit.IssueResultsWriteNote), issueResultsAtACut),
		Description: issueResultsText,
		Handler:     (&Server{Server: s}).listIssueResultsV2,
		Resource:    "results", Kind: routing.KindCollection, Key: "{id}",
		Query:        issueResultsV2Query{},
		Shape:        core.RouteShape{Status: http.StatusOK, Response: checkkit.ResultsPage{}},
		AbsentFields: []asof.AbsentField{},
		List:         routing.ListBounds{Default: routing.DefaultListLimit, Max: routing.MaxListLimit, Counts: true},
		Orders:       issueResultsOrders,
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.LimitRefusal, core.ValueInvalidRefusal, core.FormNotServedAtACutRefusal, documentkit.IssueMissingRefusal,
			{Condition: apicode.PageTokenUnreadable, Code: apicode.PageTokenInvalid},
			{Condition: apicode.ContinuationOfOtherFilters, Code: apicode.PageTokenFilters},
			core.DocumentServiceDownRefusal, core.DocumentNewerContentRefusal,
			{Condition: apicode.DocumentHistoryUnloadable, Code: apicode.DocumentUnloadable},
			{Condition: apicode.DocumentOutsideSchema, Code: apicode.DocSchema},
		},
		RefusalForm: routing.RefusalProblem,
	}
}

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	entry := issueResultsRow(s)
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/results", Versions: routing.OnlyV2,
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
