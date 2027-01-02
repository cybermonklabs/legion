package comments

import (
	"net/http"
	"slices"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
	"github.com/sjawhar/envoy/internal/dispatch/platform/resource"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// ListPaging is the paging of the list, oldest first. The statement that reads a page names its rows listed.
var ListPaging = resource.PagedBy(keyset.Order{Name: "created_at", Fixed: true, Columns: []keyset.Column{
	{SQL: "listed.created_at", Type: keyset.Time}, {SQL: "listed.id", Type: keyset.UUID},
}})

// largestPage is the most comments that a page holds. The server does not start where the maximum of ListInput.Limit says another number.
const largestPage = 5000

var List = routing.Declare(Operations, routing.Operation[ListInput, ListAnswer]{
	Huma: huma.Operation{
		Method: http.MethodGet,
		Path:   "/comments",
		Description: "List the comments of an issue, oldest first: its own, its messages, those in its documents, those under its questions, and the replies. " +
			"A deleted comment stays in the list and names who deleted it. " +
			"404 ISSUE_NOT_FOUND for an issue that does not exist or that the caller may not see.",
	},
	Policy: routing.Policy{
		Resource:      "comments",
		Kind:          routing.KindCollection,
		Key:           "{id}",
		Versions:      routing.OnlyV2,
		Caller:        routing.Caller{Kind: routing.CallerSignedIn},
		Sight:         routing.SightFiltered,
		OnRequestPool: true,
		CrossProject:  true,
		Read: routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfAnswers, AtACut: "At a cut the list has the comments that existed then, " +
			"each with the body, the edited_at and the resolution that it had then, and the next of a page keeps the cut. " +
			"A comment deleted after the cut reads as deleted, with its deleted_at and without its body."},
		AbsentFields: asof.StillRequiring("The answers of other reads hold this member in the same type, and they give it always.", asof.CommentItemFields("/items/*"),
			"/items/*/reply_block/text", "/items/*/reply_block/removed", "/items/*/anchor/orphaned", "/items/*/anchor/block_id"),
		List:   routing.ListBounds{Default: routing.DefaultListLimit, Max: largestPage, Counts: true},
		Orders: ListPaging.Orders(),
		Refusals: slices.Concat(resource.ListRefusals, ListPaging.Refusals(), []apicode.Refusal{
			{Condition: apicode.IssueMissing, Code: apicode.IssueNotFound},
		}),
	},
})

type ListInput struct {
	routing.Chain
	routing.PastTime
	Issue     string   `query:"issue" required:"true" doc:"The key of the issue."`
	Include   []string `query:"include" enum:"deliveries" doc:"The parts that each row has only where the query asks for them: deliveries."`
	Limit     int      `query:"limit" minimum:"0" maximum:"5000" default:"50" doc:"The most comments that the page holds. 0 answers no comment and no next page, and the count alone."`
	PageToken string   `query:"page_token" doc:"The place of this page. The next of the page before it holds it: send that address as it stands."`
}

// ListAnswer holds a CommentList, or its JSON as bytes with their ContentType.
type ListAnswer struct {
	routing.JSONOf[CommentList]
	ContentType string `header:"Content-Type" hidden:"true"`
	Body        any
}

// CommentList is one page of the list.
type CommentList struct {
	dispatchwire.List[displaymodel.CommentItem]
}
