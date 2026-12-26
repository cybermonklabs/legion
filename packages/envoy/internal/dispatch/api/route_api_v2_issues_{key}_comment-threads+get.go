package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/comment-threads", Auth: authAny, Versions: onlyV2,
		Sight: sightPath,
		// It reads the comments, their side tables and the comment list's watermark as they stand now,
		// and no record of a past time: no /api/v1 row names it as its successor.
		Read: readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
		Description: threadLogDescription(
			"An issue's comment threads, the successor of the order=activity page of GET /api/v1/issues/{key}/comments.",
			"A comment thread is a comment with no reply_to and no ask_id, and each comment whose reply_to names it. An item is the first "+
				"comment's own fields at top level, as GET /api/v2/comments/{id} answers them, and replies, the thread's other comments "+
				"oldest first, each as that read answers a reply. A comment with an ask_id is an "+
				"entry of its ask's thread on GET /api/v2/issues/{key}/ask-threads, and of no comment thread.",
			"with_person=true keeps each thread that holds an entry a person wrote, an anchored first comment or a reply that stores a quote, "+
				"and with_person=false each other thread; each item carries with_person, true or false. "+
				"artifact=<document id> keeps each thread whose first comment is anchored in that document, with all its replies.",
			"The answer carries an ETag over the comment list's watermark, which moves for every write the page shows, a delivery attempt "+
				"that appends no event included, and every parameter of the request; If-None-Match answers 304."),
		Handler:  s.listIssueCommentThreadsV2,
		Resource: "comment-threads", Kind: kindLog, Position: threadActivityPosition,
		Query: commentThreadsV2Query{},
		List:  listBounds{Default: contracts.DefaultThreadPageLimit, Max: contracts.MaxThreadPageLimit},
		Shape: routeShape{
			Status: http.StatusOK, Response: page[commentThreadV2]{},
			Also: []routeAnswer{{Status: http.StatusNotModified}},
		},
		Refusals: listRefusals(issueMissingRefusal, positionRefusal, actingSessionMismatchRefusal),
	}
})
