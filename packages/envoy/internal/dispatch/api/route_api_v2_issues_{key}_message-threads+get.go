package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/message-threads", Auth: authAny, Versions: onlyV2,
		Sight: sightPath,
		// It reads the issue's root messages, the messages under them and their delivery attempts as they
		// stand now, and no record of a past time: no /api/v1 row names it as its successor.
		Read: readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
		Description: threadLogDescription(
			"An issue's message threads, the successor of the order=activity page of GET /api/v1/issues/{key}/messages.",
			"A message thread is a root message and every message under it at any depth. An item is the root message's own fields at top level "+
				"with the root's delivery attempts, and replies, every message under it, oldest first, each with its own attempts, as "+
				"GET /api/v2/messages/{id} answers them.",
			"with_person is true where a person wrote an entry of the thread or its root names no target, false where its root targets a role or "+
				"a session and no person wrote an entry, and none for a thread whose root the Legion daemon of the issue's project wrote, "+
				"the session legion-daemon:<PROJECT> (legion-daemon:ACME on an ACME issue), whoever wrote its other entries. "+
				"with_person=true, false or none keeps the threads of that value, and each item carries with_person, null where it is none.",
			"The answer carries an ETag over the page's bytes and every parameter of the request; If-None-Match answers 304."),
		Handler:  s.listIssueMessageThreadsV2,
		Resource: "message-threads", Kind: kindLog, Position: threadActivityPosition,
		Query: messageThreadsV2Query{},
		List:  listBounds{Default: contracts.DefaultThreadPageLimit, Max: contracts.MaxThreadPageLimit},
		Shape: routeShape{
			Status: http.StatusOK, Response: page[messageThreadItemV2]{},
			Also: []routeAnswer{{Status: http.StatusNotModified}},
		},
		Refusals: listRefusals(issueMissingRefusal, positionRefusal),
	}
})
