// Package searches declares what Dispatch's own programs read and write of its searches: the record of
// each search, the hit that a person opened from one, and how much of the search index is filled. Package
// search of internal/dispatch/api holds the handlers (SearchOperations).
package searches

import (
	"net/http"
	"strconv"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
	"github.com/sjawhar/envoy/internal/dispatch/platform/resource"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Operations is the module's set.
var Operations = routing.NewSet("searches", routing.Policy{Versions: routing.OnlyInternal})

// RecordsPaging is the order of the search records, the oldest search first. Its columns are those of the
// row r of search_records.
var RecordsPaging = resource.PagedBy(keyset.Order{Name: "searched_at", Fixed: true, Columns: []keyset.Column{
	{SQL: "r.searched_at", Type: keyset.Time}, {SQL: "r.id", Type: keyset.UUID},
}})

var readNoHistory = routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory}

// Records is the list of the search records.
var Records = routing.Declare(Operations, routing.Operation[RecordsInput, RecordsAnswer]{
	Huma: huma.Operation{
		Method: http.MethodGet,
		Path:   "/search-records",
		Description: "The record of each search that Dispatch handled from from up to, but not at, to, the oldest first. from and to are at most " +
			strconv.Itoa(int(RecordsWindowMax/time.Hour)) + " hours apart: a wider window is 400 " + apicode.SearchRecordsWindowOver24Hours.Name() + ". " +
			"A record is kept 90 days after its search. Its source is the address that searched, or answerer for a search of an answer run. " + RecordText +
			" searched_at is when the search began, and its record is stored once it has answered, up to " +
			searchkit.SearchRecordStoreTimeout.String() + " after that answer. So a read of every page should end its window at least the search's own time plus " +
			"that long before now.",
	},
	Policy: routing.Policy{
		Caller:        routing.Caller{Kind: routing.CallerSignedIn},
		Sight:         routing.SightFiltered,
		Internal:      routing.InternalAddress{Programs: []routing.Program{routing.SearchMeasure, routing.AnyProgram}},
		OnRequestPool: true,
		Read:          readNoHistory,
		Resource:      "search-records",
		Kind:          routing.KindLog,
		Key:           "{id}",
		TimeFields:    []string{"searched_at"},
		List:          resource.Bounds,
		Orders:        RecordsPaging.Orders(),
		Refusals: append(RecordsPaging.Refusals(),
			apicode.Refusal{Condition: apicode.ValueInvalid, Code: apicode.InvalidInput},
			apicode.Refusal{Condition: apicode.SearchRecordsWindowOverADay, Code: apicode.SearchRecordsWindowOver24Hours}),
	},
})

// NoteOpened is the web page's report of a hit that a person opened.
var NoteOpened = routing.Declare(Operations, routing.Operation[NoteOpenedInput, NoteOpenedAnswer]{
	Huma: huma.Operation{
		Method:        http.MethodPatch,
		Path:          "/search-records/{id}",
		DefaultStatus: http.StatusCreated,
		Description: "Note on a search's record a hit that the caller opened from it. id is the search_id that the search's answer carried. " +
			"kind and id of the body name the hit as that answer did, and rank is its 1-based place in the answer's results plus the answer's offset, " +
			"not its place on screen. A hit is noted once: a second request for it answers the hit as it was first noted. " +
			"404 SEARCH_RECORD_NOT_FOUND is an id of no record that the caller may see. A search stores its record once it has answered, so a hit that was " +
			"opened at once can be sent again a moment later, under a new Idempotency-Key. " +
			"403 SEARCH_RECORD_NOT_YOURS is a search of another caller. " +
			"409 OPENED_HIT_NOT_AT_RANK is a hit that the record does not hold at that rank, or that the caller may not see now. " +
			"The caller of a search may note a hit of it even where the record is in no list that the caller reads, unless the search named a project that the caller does not see. " +
			"A hit belongs to the caller's search and to no project.",
	},
	Policy: routing.Policy{
		Caller:       routing.Caller{Kind: routing.CallerSignedIn},
		Sight:        routing.SightFiltered,
		Internal:     routing.InternalAddress{Programs: []routing.Program{routing.WebPage}},
		Scope:        routing.ScopeSession,
		SharedKeysOf: "POST /api/v2/search-records/{id}/opened-hits",
		KeptAnswer:   routing.KeptNoProject,
		Resource:     "search-records",
		Kind:         routing.KindItem,
		Key:          "{id}",
		IDs:          &routing.IDRoute{Reason: "a search record id: the search_id one search's answer carried"},
		NoCommand:    "program-only:web-page",
		Refusals: []apicode.Refusal{
			{Condition: apicode.SearchRecordMissing, Code: apicode.SearchRecordNotFound},
			{Condition: apicode.SearchRecordOfAnotherCaller, Code: apicode.SearchRecordNotYours},
			{Condition: apicode.OpenedHitNotAtItsRank, Code: apicode.OpenedHitNotAtRank},
		},
	},
})

// Coverage is how much of the search index is filled.
var Coverage = routing.Declare(Operations, routing.Operation[CoverageInput, CoverageAnswer]{
	Huma: huma.Operation{
		Method: http.MethodGet,
		Path:   "/search-coverage",
		Description: "How much of meaning search's index is filled: the embedder that the server is configured with, its identity, its place (bedrock, azure, or dev for a " +
			"local harness) and its model, each null where it has none. Then, in total and for each kind (issue, document_block, comment_block, message_block, " +
			"ask_part), how many items search can find, how many have a current vector of that embedder, how many lack one, how many failed for good, and how many " +
			"seconds the oldest item that lacks one has waited, null where none does. not_indexed names each kind of node that neither leg of search holds a row " +
			"of, with how many the database holds. Every number is of one snapshot of the database. A refusal is no count of zero: ask again later. 503 " +
			"SEARCH_COVERAGE_TIMEOUT is a count that took longer than its 10 seconds. 503 SEARCH_COVERAGE_NOT_FILLED is a server whose search upkeep is not active " +
			"yet and whose older counts no longer work. 503 SEARCH_COVERAGE_FOLD_BEHIND is more than 100,000 changes that are not counted yet. The report counts the " +
			"items of every project, so only a caller who may read every project, and is no limited member, gets it. Any other is answered 404 NOT_FOUND.",
	},
	Policy: routing.Policy{
		Caller:        routing.Caller{Kind: routing.CallerSignedIn},
		Sight:         routing.SightFiltered,
		Internal:      routing.InternalAddress{Programs: []routing.Program{routing.SearchMeasure, routing.CoverageProbe}},
		OwnerRules:    []ownerrule.Rule{store.OwnerReadsSearchCoverage},
		OnRequestPool: true,
		Read:          readNoHistory,
		Resource:      "search-coverage",
		Kind:          routing.KindReport,
		Refusals: []apicode.Refusal{
			{Condition: apicode.SearchCoverageTimedOut, Code: apicode.SearchCoverageTimeout},
			{Condition: apicode.SearchCoverageCountsUnfilled, Code: apicode.SearchCoverageNotFilled},
			{Condition: apicode.SearchCoverageCountsBehind, Code: apicode.SearchCoverageFoldBehind},
			{Condition: apicode.SearchCoverageOutOfReach, Code: apicode.NotFound},
		},
	},
	Answers: routing.AnswerForm{
		NoETag: "Its oldest_lacking_seconds, in total and in each kind, is the seconds from the oldest item that " +
			"lacks a vector to the read's now(), so it moves each second while any item waits.",
	},
})

type RecordsInput struct {
	routing.Chain
	resource.TokenPage
	From           time.Time              `query:"from" required:"true" doc:"The first time of the window, which it holds."`
	To             time.Time              `query:"to" required:"true" doc:"The end of the window, which it does not hold."`
	CallerKind     string                 `query:"caller_kind" enum:"user,session,token,service,broker-token,shared-token,anonymous"`
	ClientPrefix   string                 `query:"client_prefix" doc:"The start of the client, compared as written."`
	Source         string                 `query:"source" enum:"/api/v1/search,/api/v1/search/results,/api/v2/search-results,/api/v2/search,answerer"`
	KeywordsOnly   routing.Optional[bool] `query:"keywords_only"`
	FallbackReason string                 `query:"fallback_reason" enum:"no_embedder,embed_timeout,embed_cancelled,embed_failed,meaning_timeout,none" doc:"none keeps the searches that did not fall back."`
	Status         string                 `query:"status" enum:"ok,failed,timed_out,canceled"`
	RealCallers    bool                   `query:"real_callers" doc:"true keeps the searches of real callers alone (real_caller)."`
}

type RecordsAnswer struct {
	Body dispatchwire.List[SearchRecordRead]
}

type NoteOpenedInput struct {
	routing.Chain
	ID   string `path:"id" doc:"The search_id that the search's answer carried."`
	Body SearchOpenedHitInput
}

// SearchOpenedHitInput names the hit that a person opened.
type SearchOpenedHitInput struct {
	Kind string `json:"kind" required:"true"`
	ID   string `json:"id" required:"true"`
	Rank int    `json:"rank" required:"true"`
}

type NoteOpenedAnswer struct{ Body SearchOpenedHit }

// SearchOpenedHit is an opened hit as it is stored.
type SearchOpenedHit struct {
	SearchID string    `json:"search_id"`
	Rank     int       `json:"rank"`
	Kind     string    `json:"kind"`
	ID       string    `json:"id"`
	OpenedAt time.Time `json:"opened_at"`
}

type CoverageInput struct{ routing.Chain }

type CoverageAnswer struct{ Body model.SearchCoverage }
