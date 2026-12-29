package api

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/known-sessions", Caller: callerRule{Kind: callerSignedIn}, Versions: onlyV2,
		Sight: sightUntilPrivate,
		Read:  s.declaredRead("GET /api/v1/agents/known"),
		Description: fmt.Sprintf("Which of the sessions the repeated id parameter names (1 to %d session ids) "+
			"Dispatch holds any record of, so a page links a dispatch://agent/<session "+
			"id> reference only where that conversation exists, an ended session's included, "+
			"in the order asked, each once, and no row for an id with no record. A record is the registry "+
			"copy GET /api/v2/agents lists (whatever its age), an event the session wrote, a message targeted at it, "+
			"a message or comment delivery to it, a file or image of its conversation, or an ask it follows; title "+
			"is the registry copy's, null where that copy lists the session with none or does not list it. One "+
			"statement answers the whole batch. limit 1 to %d (default %d, so one page holds the whole batch) and "+
			"offset; {items, total, limit, offset}, total the sessions found. No id, more than %d, a value that is "+
			"no session id, or one longer than %d bytes, the longest session id a reference in text names, is 400 "+
			"INVALID_QUERY naming the parameter. Every authenticated caller reads it: a session's record belongs "+
			"to no project.", contracts.KnownSessionsMax, contracts.KnownSessionsMax,
			contracts.KnownSessionsMax, contracts.KnownSessionsMax, knownSessionIDMax),
		Handler:  s.listKnownSessionsV2,
		Resource: "known-sessions", Kind: kindCollection,
		Query:       knownSessionsV2Query{},
		List:        listBounds{Default: contracts.KnownSessionsMax, Max: contracts.KnownSessionsMax},
		Shape:       routeShape{Status: http.StatusOK, Response: page[knownSession]{}},
		Refusals:    listRefusals(apicode.Refusal{Condition: apicode.KnownSessionIDsInvalid, Code: apicode.InvalidQuery}),
		RefusalForm: RefusalProblem,
	}
})
