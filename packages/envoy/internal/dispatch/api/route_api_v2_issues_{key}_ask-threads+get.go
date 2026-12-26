package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/ask-threads", Auth: authAny, Versions: onlyV2,
		Sight: sightPath,
		// It reads the issue's asks, the comments of their threads and their answers as they stand now, and
		// no record of a past time: no /api/v1 row names it as its successor.
		Read: readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
		Description: threadLogDescription(
			"An issue's ask threads, the successor of the order=activity page of GET /api/v1/issues/{key}/asks.",
			"An ask's thread is the ask, each comment whose ask_id names it, and the answer and the resolution the ask holds now (a person's "+
				"decline among them), each written by its actor at its own at; an answer or a resolution a later one replaced is no entry. "+
				"An item is the ask as GET /api/v2/issues/{key}/asks answers it, including opened_event_id. "+
				"include=thread adds each ask's thread.",
			"state=all (the default), open or answered. The route takes no with_person, and its items carry none.",
			"The answer carries an ETag over the page's bytes and every parameter of the request; If-None-Match answers 304."),
		Handler:  s.listIssueAskThreadsV2,
		Resource: "ask-threads", Kind: kindLog, Position: threadActivityPosition,
		Query: askThreadsV2Query{},
		List:  listBounds{Default: contracts.DefaultThreadPageLimit, Max: contracts.MaxThreadPageLimit},
		Shape: routeShape{
			Status: http.StatusOK, Response: page[askThreadItemV2]{},
			Also: []routeAnswer{{Status: http.StatusNotModified}},
		},
		Refusals: listRefusals(issueMissingRefusal, positionRefusal, actingSessionMismatchRefusal),
	}
})
