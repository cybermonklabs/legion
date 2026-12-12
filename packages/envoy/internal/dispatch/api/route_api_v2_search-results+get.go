package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/search-results", Auth: authAny, Versions: onlyV2,
		Read: answersAtACut(declaredRead("GET /api/v1/search/results"), asOfSearchV2AtACut, "project twice", "to"),
		Description: searchResultsV2Description + " " +
			routeDescriptionNumbers.Sprintf("q is measured after trimming, with a maximum of %d UTF-16 code units "+
				"because it travels in the URL. A query containing only stop words succeeds with an empty items "+
				"page. Present-time hits carry snippets with <mark> highlights and dashboard href links. "+
				"An ask hit's ask member records its search-time state. Open gives {state: \"open\"}. "+
				"Answered gives {state: \"answered\", answer}, with the latest answer. Resolved gives "+
				"{state: \"resolved\", resolution, answer?}, omitting answer if nobody answered. Its excerpt "+
				"comes from indexed text. A meaning hit can name block_id for the highest-ranking matching block or "+
				"ask part: a message block, an ask question, option or answer part, or a document or comment block. "+
				"A document or comment hit names its block at a past time, and at the present time when its own "+
				"nearest window ranks it within its kind's window budget, as described above. Issue hits omit "+
				"block_id. So does a hit with no meaning score: each hit of a keywords_only search, and a hit that "+
				"only its words matched and that no window ranks, such as a present-time comment or document hit "+
				"beyond its kind's budget. reachable draws from each leg's best candidates "+
				"per kind. search_id identifies the search record used to report an opened hit. Older builds can "+
				"omit it. At a cut, the following timing bounds replace the regular statement bound. ",
				contracts.SearchQueryMax) +
			searchTimingDescription() +
			"For present-time searches, DISPATCH_SEARCH_HEDGE_AFTER can start the keyword query beside the " +
			"meaning query. A nonempty keyword fallback after a meaning timeout carries degraded: \"meaning_timeout\". " +
			"Otherwise a statement timeout gives 503 SEARCH_TIMEOUT. The web app and CLI do not automatically " +
			"retry that refusal. The web app does not repeat a search merely because degraded says meaning_timeout. " +
			routeDescriptionNumbers.Sprintf("When all %d meaning slots are held, a search waits up to %s for a slot, "+
				"then searches by keywords alone. A nonempty fallback answers with degraded: \"embedder_unavailable\"; "+
				"an empty fallback gives 503 SEARCH_BUSY with Retry-After: %d. The web app uses that header to wait "+
				"before retrying; the CLI searches once and tells the agent to continue without it. Keyword-only "+
				"searches take no meaning slot. Related-item checks use at most %d of these %d slots. ",
				meaningSearchLimit, secondsDescription(meaningSlotWait), searchBusyRetryAfterSeconds,
				meaningSearchLimit-1, meaningSearchLimit) +
			"If full indexed text would exceed PostgreSQL's search-vector size limit, the keyword index uses its opening part.",
		Handler:  s.searchResultsV2,
		Resource: "search-results", Kind: kindCollection,
		TimeFields: []string{"written_at"}, CrossProject: true,
		Query: searchResultsV2Query{},
		Shape: routeShape{
			Status: http.StatusOK, Response: searchResultsV2{},
			NoETag: "Each read records a search of its own: its search_id is a new id for each read " +
				"(newSearchTrace, searchResultsV2), and its took_ms is the time that read's search took " +
				"(runKeywordSearch, runMeaningSearch).",
		},
		List: listBounds{Default: searchDefaultLimit, Max: searchMaxLimit},
		Refusals: listRefusals(queryProjectMalformedRefusal, numberProjectMalformedRefusal, issueStatusInvalidRefusal,
			searchAuthorInvalidRefusal, valuePastBoundRefusal, searchTimedOutRefusal, searchPastTheFillRefusal,
			searchBusyRefusal, searchItemsNotFilledRefusal),
	}
})
