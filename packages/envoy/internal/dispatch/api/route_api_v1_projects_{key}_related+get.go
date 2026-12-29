package api

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/projects/{key}/related",
	Caller:  routing.Caller{Kind: routing.CallerSignedIn},
	Sight:   routing.SightPath,
	Description: fmt.Sprintf("Run the related-item check an issue create runs, over ?title= and ?text= (checked as the title, a newline and the text; either alone is enough), writing no issue, ask, suggestion or related_checks record. A check whose text holds a word to weigh, of a project that has no term statistics yet, starts the refresh that writes them, as every related-item check does. ?exclude_issue= leaves that issue of the project and everything it holds out of the results and out of the word statistics (400 EXCLUDE_ISSUE_INPUT when it is not an issue of the project); ?exclude_issues=, repeated, leaves each of up to %d issues of the project out of the results alone, so a draft can leave out a whole subtree without changing how rare its words are (400 EXCLUDE_ISSUE_INPUT for a longer list or for a key the project does not hold); ?keywords_only=true skips meaning search. %s It waits at most 5 seconds and answers the create's advice.suggestions shape: outcome found, none or not_made (a blank text is 200 not_made, the reason in missing), search, search_note, search_query and related, with up to 3 open issues before any item of another kind and everything a done issue owns last. This form answers no other_projects: its caller is the dashboard's new-issue dialog, which runs the check for each burst of typing and draws the items of the asking project alone. Title and text over %d characters together are 400 CAP_EXCEEDED; POST takes a longer text. An unknown project is 404 PROJECT_NOT_FOUND. Its /api/v2 successor, the route its Link names, is a POST: POST /api/v2/projects/{key}/related-searches takes these fields in its JSON body."+
		" A private project the caller may not read is 404 PROJECT_NOT_FOUND, as an unknown project is."+
		" GET reads the fields from the query and allows repeated exclude_issues. The combined title and "+
		"text, with their separating newline, must fit %s UTF-16 code units. A longer value returns 400 "+
		"CAP_EXCEEDED. An invalid project key returns 400 INVALID_PROJECT. An unknown project returns 404 "+
		"PROJECT_NOT_FOUND.",
		relatedExcludeLimit, core.SearchOwnWindowBudgetDescription(), contracts.SearchQueryMax, core.RouteDescriptionNumbers.Sprintf("%d", contracts.SearchQueryMax),
	),
	Handler: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&server{Server: apiMoveServer}).getRelated(arg0, arg1)
	},
	Successor: core.DeletedFor(http.MethodPost, "/projects/{key}/related-searches"),
	Read:      routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory, WriteNote: "When the project has no search_term_totals row, the related-item check starts a refresh of the project's term statistics on the server's own context (ensureSearchTermStats, once per project and process): it inserts and updates search_term_totals, deletes and inserts search_term_stats, and deletes the project's search_term_queue rows. The statistics are a cache of what the project holds, which every related check reads and the first to find them missing rebuilds; nothing else is written."},
	Shape: core.RouteShape{
		Status: http.StatusOK, Response: displaymodel.Suggestions{}, Params: relatedQuery{},
	},
})
