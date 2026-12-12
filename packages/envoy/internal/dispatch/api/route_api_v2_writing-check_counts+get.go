package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/writing-check/counts", Auth: authAny,
		Read: readNoHistory,
		Description: "Daily writing-check counts over every project. Only a credential that may read every project " +
			"may read this report. Other signed-in callers get 404 NOT_FOUND before any count is read. " +
			"first and last are inclusive UTC days, YYYY-MM-DD. last defaults to today and first to 13 days before last. " +
			"The range must be ordered, at most 366 days, and start no earlier than 365 days before today " +
			"(400 INVALID_QUERY otherwise). {first, last, days, items, total, limit, offset}: days contains every " +
			"requested day, including empty days, with raw decision totals by outcome and route. items is a page " +
			"of day/project/person rows in that ascending order, with word_questions, texts, texts_unread, asks_answered, " +
			"asks_replied_before_answer, rewrite_uses and define_uses. limit is 1 to 200, default 50. offset is zero or more. " +
			"Days covers the whole range even on an empty page. Retained decisions have 366 days of retention, " +
			"other raw decisions 90, so older raw outcome totals can be partial. Each count runs under a 10 s " +
			"statement_timeout; a count that runs past it answers 503 WRITING_CHECK_COUNTS_TIMEOUT, whose counts are " +
			"unknown and no count of zero, to be asked again later.",
		Handler:  s.getWritingCheckCounts,
		Resource: "counts", Kind: kindCollection,
		Query: writingCheckCountsQuery{},
		Shape: routeShape{Status: http.StatusOK, Response: store.WritingCheckCounts{},
			NoETag: "Its default range follows the server's UTC clock (getWritingCheckCounts)."},
		Refusals: listRefusals(
			apicode.Refusal{Condition: apicode.WritingCheckCountsRangeInvalid, Code: apicode.InvalidQuery},
			apicode.Refusal{Condition: apicode.WritingCheckCountsOutOfReach, Code: apicode.NotFound},
			apicode.Refusal{Condition: apicode.WritingCheckCountsTimedOut, Code: apicode.WritingCheckCountsTimeout}),
	}
})
