// Package search declares Dispatch's search: one list of what a few words find in the issues, the
// documents and what people and agents wrote about them.
package search

import (
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// Operations is the module's set.
var Operations = routing.NewSet("search", routing.Policy{})

var List = routing.Declare(Operations, routing.Operation[ListInput, ListAnswer]{
	Huma: huma.Operation{
		Method: http.MethodGet,
		Path:   "/search",
		Description: "Search the issues, documents, asks and comments of the projects that the caller may read now. " +
			"Each match stands on one list across the kinds, by its place in two searches: one by the words of q, and one by their meaning. " +
			"Nothing of a project that the caller may not read is in a page, a count or a rank.\n\n" +
			"q is read in these forms. Plain words match an item that holds any of them, and a rare word weighs more than a common one. " +
			"A \"phrase\" holds its words together, -word leaves out the items that hold the word, and OR in capitals offers what stands on either side of it. " +
			"An issue key such as INFRA-1042, or its number alone, puts that issue first; with kind=issue and no other kind, a whole key finds that issue or nothing. " +
			"Where q is one whole key of a project that the caller may read, and nothing else, a search of the present without keywords_only reads no text: below the issue it lists each item outside it that references it, once, the newest reference first. " +
			"A number of 10 or more digits, such as the id of a GitHub run, puts first the items whose own text holds it, where no kind is named. " +
			"The name of a document's file finds that document. " +
			"The member query says which operators were read, how many words the search by words left out, and whether it dropped the conditions of q because nothing met them.\n\n" +
			"The list has no fixed order. Each page ranks anew, and the token in next holds only how many hits came before, so between two pages a hit can come twice or not at all. " +
			"offset is that count for this page. So the place of a hit in the whole search, which the record of an opened hit takes as its rank, is offset plus its place on the page, counted from 1. " +
			"total is how many items match, counted to " + strconv.Itoa(contracts.SearchTotalCap) + ", and reachable how many of them the pages reach.\n\n" +
			"degraded says that the answer is less than a whole search, and why: " +
			contracts.SearchDegradedEmbedderUnavailable + " and " + contracts.SearchDegradedMeaningTimeout + " where only the words were searched, " +
			contracts.SearchDegradedMeaningPartial + " where the search by meaning left out some projects, and " +
			contracts.SearchDegradedIndexesBuilding + " while an index is built after a deploy. " +
			"A search that did not finish is 503 SEARCH_TIMEOUT or SEARCH_BUSY, and never an empty page. " +
			"Where the server has a reranker, it orders the first 50 hits of a search of the present whose request asks for it, or of each such search where the server is set so. Where that fails, the hits keep their earlier order, and rerank_fallback says why.",
	},
	Policy: routing.Policy{
		Versions:   routing.OnlyV2,
		Resource:   "search",
		Kind:       routing.KindCollection,
		Caller:     routing.Caller{Kind: routing.CallerSignedIn},
		Sight:      routing.SightFiltered,
		TimeFields: []string{"written_at"}, CrossProject: true,
		Read: routing.Read{
			Writes: routing.ReadWritesNothing, AsOf: routing.AsOfAnswers,
			AtACut: "At a cut the search reads the text that each item had then, and keeps what the caller may read now. " +
				"Comments and documents are found by their words alone, and issues and asks by words and meaning. " +
				"A post that was deleted since is no hit. total has no cap. " +
				"to and a second project are each 400 " + contracts.DispatchAsOfNotServed + ". " +
				"A time that the index of past text has not reached is 409 " + contracts.DispatchAsOfSearchNotFilled + ", and " +
				contracts.DispatchAsOfFilledThroughHeader + " names the time that it has reached, if any.",
			WriteNote: "Writes nothing itself. Each search stores its record, one insert into search_records, on the server's own context once the handler has its answer, " +
				"whatever the credential, a read-only token's included. The record changes nothing the operation answers.",
		},
		AbsentFields: asof.StillRequiring("The web app draws each hit from it, and each hit of an answer at the present has it.",
			asof.SearchFields("/items/*"), "/items/*/href", "/items/*/snippet"),
		List: routing.ListBounds{Default: 20, Max: 50},
		// No place of an order stands in the token, so the handler reads it.
		OwnPage: func(url.Values) bool { return true },
		Refusals: []apicode.Refusal{
			{Condition: apicode.ValueInvalid, Code: apicode.InvalidInput},
			{Condition: apicode.ValuePastBound, Code: apicode.CapExceeded},
			{Condition: apicode.PageTokenUnreadable, Code: apicode.PageTokenInvalid},
			{Condition: apicode.ContinuationOfOtherFilters, Code: apicode.PageTokenFilters},
			{Condition: apicode.FormNotServedAtACut, Code: apicode.AsOfNotServed},
			{Condition: apicode.SearchIndexNotFilledToCut, Code: apicode.AsOfSearchNotFilled},
			{Condition: apicode.SearchTimedOut, Code: apicode.SearchTimeout},
			{Condition: apicode.SearchAtCapacity, Code: apicode.SearchBusy},
		},
	},
	Answers: routing.AnswerForm{
		NoETag: "Each read records a search of its own: its search_id is a new id for each read, and its took_ms is the time that the search took.",
	},
})

type ListInput struct {
	routing.Chain
	routing.PastTime
	Q             string                      `query:"q" required:"true" doc:"The words to search for, at least 2 characters or one digit, and at most 1000 UTF-16 units."`
	Project       []string                    `query:"project,explode" doc:"Keeps the items of these projects. Without it, those of every project that the caller may read."`
	NumberProject string                      `query:"number_project" doc:"The project in which a number alone names an issue, where project names none. It narrows nothing."`
	Kind          []string                    `query:"kind,explode" enum:"issue,document,comment,ask" doc:"Keeps the items of these kinds, before anything is ranked or counted."`
	Status        string                      `query:"status" closedset:"issue_status" doc:"Keeps the items whose issue has this status."`
	Author        string                      `query:"author" doc:"Keeps the items that this actor wrote: a person's login or a session id."`
	From          routing.Optional[time.Time] `query:"from" doc:"Keeps the items last written at this time or later."`
	To            routing.Optional[time.Time] `query:"to" doc:"Keeps the items last written before this time."`
	KeywordsOnly  bool                        `query:"keywords_only" doc:"Searches by words alone, and makes no call to a model."`
	Limit         int                         `query:"limit" minimum:"1" maximum:"50" default:"20" doc:"The most hits of the page."`
	PageToken     string                      `query:"page_token" doc:"Names a later page. It stands in next, which is sent as it is."`
}

type ListAnswer struct{ Body HitPage }

type HitPage struct {
	Items             []displaymodel.SearchResult `json:"items"`
	Total             int                         `json:"total" doc:"How many items match, of those that the caller may see."`
	Next              *string                     `json:"next" doc:"The address of the next page, to be sent as it stands, or null on the last page."`
	Offset            int                         `json:"offset" doc:"How many hits stand before this page."`
	Reachable         int                         `json:"reachable" doc:"How many of the matches the pages reach, with each issue that stands above its own document."`
	TotalCapped       bool                        `json:"total_capped,omitempty" doc:"More items may match than total says."`
	TookMS            int64                       `json:"took_ms"`
	Degraded          string                      `json:"degraded,omitempty" doc:"Why the answer is less than a whole search."`
	RerankFallback    string                      `json:"rerank_fallback,omitempty" enum:"timed_out,failed" doc:"Why the reranker did not order the hits."`
	FileBytesSearched int                         `json:"file_bytes_searched,omitempty" doc:"How many bytes of an uploaded file the search reads, from its start. A hit whose file is longer has this member too. Absent where the search reads no file."`
	Query             model.SearchQueryReading    `json:"query" doc:"How q was read."`
	Filters           HitFilters                  `json:"filters" doc:"What the search was narrowed by."`
	SearchID          string                      `json:"search_id,omitempty" doc:"The record of this search."`
}

type HitFilters struct {
	Project []string   `json:"project" doc:"Empty for every project."`
	Status  string     `json:"status,omitempty" closedset:"issue_status"`
	Author  string     `json:"author,omitempty"`
	From    *time.Time `json:"from,omitempty"`
	To      *time.Time `json:"to,omitempty"`
}
