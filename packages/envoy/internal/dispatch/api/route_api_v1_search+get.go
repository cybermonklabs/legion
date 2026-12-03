package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/search",
	Auth:    authAny,
	Description: searchDescription(searchDeclaresFour) +
		" All kinds share a ranking score. At the present time, hits include snippets with <mark> highlights " +
		"and href links into the dashboard. A page contains results, total, reachable, limit, offset, " +
		"took_ms, and search_id. limit is 1 to 50 and defaults to 20. offset is non-negative and defaults to " +
		"0. total counts all matches. reachable counts the results available to pages from up to the best 100 " +
		"candidates per kind on each search leg. search_id identifies the search record. The command bar uses " +
		"it to report an opened hit. Builds without search records omit search_id. An ask hit includes ask " +
		"with its search-time state. For open it gives {state: \"open\"}. For answered it gives {state: " +
		"\"answered\", answer} with the latest answer. For resolved it gives {state: \"resolved\", resolution, " +
		"answer?}. The last answer is absent if nobody answered. The excerpt comes from the ask's indexed " +
		"text. A meaning hit can name block_id for the highest-ranking matching block or ask part. It can " +
		"identify a document, comment, or message block, or an ask question, option, or answer part. Issue " +
		"hits and keyword-only hits omit block_id. A query with only stop words returns 200 with no results. " +
		"The server measures q after trimming. It returns 400 CAP_EXCEEDED over 1,000 UTF-16 code units " +
		"because q travels in the URL. A malformed project key returns 400 INVALID_PROJECT. If no project is " +
		"given, search spans the projects the caller can read. Invalid paging values return 400 INVALID_LIMIT " +
		"or 400 INVALID_OFFSET. A regular search statement has a 15-second limit. At a cut the meaning " +
		"statement has 9 seconds. Search scans check every second whether the client disconnected. When a " +
		"meaning statement times out, the server logs it and tries one keyword query while the request still " +
		"waits. The fallback has up to 1 second, or 6 seconds at a cut. For present-time searches, " +
		"DISPATCH_SEARCH_HEDGE_AFTER can start the keyword query beside the meaning query. A nonempty keyword " +
		"fallback page after a meaning timeout carries degraded: \"meaning_timeout\". Otherwise the statement " +
		"timeout returns 503 SEARCH_TIMEOUT. The web app and CLI do not automatically retry that refusal. The " +
		"web app does not repeat a search just because the answer says meaning_timeout. A fifth simultaneous " +
		"meaning search returns 503 SEARCH_BUSY with Retry-After: 1. The web app and CLI use that header to " +
		"wait before retrying. Keyword-only searches take no meaning slot. Related-item checks can use at " +
		"most three of the four meaning slots. GET /api/v1/search/results declares number_project, status, " +
		"author, updated_since, keywords_only, and kind. Send those filters there. This route still reads " +
		"them and returns 400 with INVALID_NUMBER_PROJECT, INVALID_STATUS, INVALID_AUTHOR, " +
		"INVALID_UPDATED_SINCE, INVALID_KEYWORDS_ONLY, or INVALID_QUERY as applicable. Older pages can still " +
		"send these filters here. If indexed text would exceed the PostgreSQL search-vector size limit, the " +
		"keyword index uses the opening part of the text.",
	Handler:   (*server).search,
	Successor: deletedFor(http.MethodGet, "/search-results"),
	Read:      readEntry{Writes: readWritesNothing, AsOf: asOfAnswers, AtACut: asOfSearchAtACut, WriteNote: searchRecordWriteNote},
	Shape:     routeShape{Status: http.StatusOK, Response: model.SearchResponse{}, Params: searchRouteQuery{}},
})
