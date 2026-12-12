package api

import (
	"net/http"
	"strconv"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/messages", Auth: authAny, Versions: onlyV2,
		Read: answersAtACut(declaredRead("GET /api/v1/issues/{key}/messages"), "At a cut the route lists the message threads that existed then, "+
			"each message with the text that it had at the cut, paged by limit and offset as now. "+
			"An issue made after the cut is 404 ISSUE_NOT_FOUND. "+asOfDeletedMessageAtACut),
		Description: "List an issue's message threads, oldest first: the root messages of the issue, a targeted one " +
			"listed like any other. " + messageThreadText + " limit 1 to 200 (default 50) and offset; {items, total, " +
			"limit, offset}. A reply naming a block carries reply_block in reads and events, otherwise null. " +
			"It gives node, ref, block_id, text and removed. text is an excerpt of at most " + strconv.Itoa(refs.BlockExcerptRunes) +
			" characters, ending before any reference crossing the cut. A block absent from the current revision has removed=true and its last excerpt. " +
			"A block quote also carries stored quote and occurrence. When the parent post is deleted, new reads and events omit those fields and set reply_block.deleted_at. " +
			"Older event payloads retain their stored excerpt and quote fields. A reply's own delete event omits them. " +
			"A reply written before deletion keeps its own body and position in the thread. 404 ISSUE_NOT_FOUND for an issue that does not exist.",
		Handler:  s.listIssueMessagesV2,
		Resource: "messages", Kind: kindCollection, Key: "{id}",
		Query:    issueMessagesV2Query{},
		Shape:    routeShape{Status: http.StatusOK, Response: page[messageThreadV2]{}},
		Refusals: listRefusals(issueMissingRefusal),
	}
})
