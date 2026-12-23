package api

import (
	"fmt"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/search",
	Auth:    authAny,
	Sight:   sightFiltered,
	Description: searchDescription(searchDeclaresFour) +
		" All kinds share a ranking score. At the present time, hits include snippets with <mark> highlights " +
		"and href links into the dashboard. A page contains results, total, reachable, limit, offset, " +
		fmt.Sprintf("took_ms, and search_id. limit is %d to %d and defaults to %d. offset is non-negative and defaults to "+
			"0. At the present time total counts matches up to %d, plus reachable hits the count leaves out; total_capped says when the count stopped at its cap. At a past time total counts every match. reachable counts the results available to pages from up to the best %d ",
			searchMinLimit, searchMaxLimit, searchDefaultLimit, contracts.SearchTotalCap, contracts.SearchKindDepth) +
		"candidates per kind on each search leg. search_id identifies the search record. The command bar uses " +
		"it to report an opened hit. Builds without search records omit search_id. An ask hit includes ask " +
		"with its search-time state. For open it gives {state: \"open\"}. For answered it gives {state: " +
		"\"answered\", answer} with the latest answer. For resolved it gives {state: \"resolved\", resolution, " +
		"answer?}. The last answer is absent if nobody answered. The excerpt comes from the ask's indexed " +
		"text. A meaning hit can name block_id for the highest-ranking matching block or ask part: a message " +
		"block, an ask question, option, or answer part, or a present-time document or comment block. A document or comment " +
		"hit names its block at the present time when its own nearest window ranks it within " +
		"its kind's window budget, as described above. At a past time, document and comment hits omit block_id and have no own-window meaning score. Issue hits omit block_id. So does a hit with no meaning " +
		"score: each hit of a keywords_only search, and a hit that only its words matched and that no window " +
		"ranks, such as a present-time comment or document hit beyond its kind's budget. A query with only stop " +
		"words returns 200 with no results. " +
		routeDescriptionNumbers.Sprintf("The server measures q after trimming. It returns 400 CAP_EXCEEDED over %d UTF-16 code units ",
			contracts.SearchQueryMax) +
		"because q travels in the URL. A malformed project key returns 400 INVALID_PROJECT. If no project is " +
		"given, search spans the projects the caller can read. Invalid paging values return 400 INVALID_LIMIT " +
		"or 400 INVALID_OFFSET. " + searchTimingDescription() +
		"For present-time searches, " +
		"DISPATCH_SEARCH_HEDGE_AFTER can start the keyword query beside the meaning query. A nonempty keyword " +
		"fallback page after a meaning timeout carries degraded: \"meaning_timeout\". Otherwise the statement " +
		"timeout returns 503 SEARCH_TIMEOUT. The web app and CLI do not automatically retry that refusal. The " +
		"web app does not repeat a search just because the answer says meaning_timeout. " +
		fmt.Sprintf("When all %d meaning slots are held, a search waits up to %s for a slot, then searches by keywords alone. A nonempty fallback answers with degraded: \"embedder_unavailable\"; an empty fallback returns 503 SEARCH_BUSY with Retry-After: %d. ",
			meaningSearchLimit, secondsDescription(meaningSlotWait), searchBusyRetryAfterSeconds) +
		"The web app uses that header to wait before retrying; the CLI sends the search once and tells the agent to " +
		"continue without it. Keyword-only searches take no meaning slot. " +
		"Related-item checks can use at most " + countWord(meaningSearchLimit-1) + " of the " + countInWords(meaningSearchLimit, "meaning slot") +
		". GET /api/v1/search/results declares number_project, status, " +
		"author, updated_since, keywords_only, and kind. Send those filters there. This route still reads " +
		"them and returns 400 with INVALID_NUMBER_PROJECT, INVALID_STATUS, INVALID_AUTHOR, " +
		"INVALID_UPDATED_SINCE, INVALID_KEYWORDS_ONLY, or INVALID_QUERY as applicable. Older pages can still " +
		"send these filters here. If indexed text would exceed the PostgreSQL search-vector size limit, the " +
		"keyword index uses the opening part of the text.",
	Handler:   (*server).search,
	Successor: deletedFor(http.MethodGet, "/search-results"),
	Read:      readEntry{Writes: readWritesNothing, AsOf: asOfAnswers, AtACut: asOfSearchAtACut, WriteNote: searchRecordWriteNote},
	Shape:     routeShape{Status: http.StatusOK, Response: displaymodel.SearchResponse{}, Params: searchRouteQuery{}},
})

// searchTimingDescription states the deployment's bounds: a server the deployment builds sets no
// cutStatementBound, searchBound or searchCutKeywordBudget, so the zero server's split at a cut,
// of SearchStatementBound, is the one it searches under.
func searchTimingDescription() string {
	meaning, keyword := (&server{}).searchBoundsAtACut()
	return fmt.Sprintf(
		"A regular search statement has a %d-second limit. A search at a cut runs under one deadline of that limit, "+
			"counted from the begin of its transaction: each of its statements has what is left of it, and its meaning statement at most %s. "+
			"A search at a cut of only comments, documents or both runs no meaning statement. "+
			"Search scans check every %s whether the client disconnected. When a "+
			"meaning statement's own limit ends it, the server logs it and tries one keyword query while the request still "+
			"waits. The fallback has up to %s, or at a cut what is left of the deadline, at most %s. "+
			"Before a fallback, a statement that the deadline at a cut ends returns 503 SEARCH_TIMEOUT naming the deadline, and no keyword query is tried; "+
			"a fallback that the deadline ends returns the 503 of the meaning statement's limit. ",
		wholeDurationUnits(SearchStatementBound, time.Second), secondsDescription(meaning),
		intervalInWords(wholeDurationUnits(searchClientConnectionCheckInterval, time.Second), "second"),
		secondsDescription(searchTimeoutFallbackBudget), secondsDescription(keyword),
	)
}

func secondsDescription(d time.Duration) string {
	unit := "seconds"
	if d == time.Second {
		unit = "second"
	}
	return fmt.Sprintf("%g %s", d.Seconds(), unit)
}
