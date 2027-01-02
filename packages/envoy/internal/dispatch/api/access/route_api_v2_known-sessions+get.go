package access

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/known-sessions", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightFiltered, OwnerRules: []store.OwnerRule{store.OwnerFindsKnownSessions},
		Read: s.DeclaredRead("GET /api/v1/agents/known"),
		Description: fmt.Sprintf("Which of the sessions the repeated id parameter names (1 to %d session ids) "+
			"Dispatch holds any record of, so a page links a dispatch://agent/<session "+
			"id> reference only where that conversation exists, an ended session's included, "+
			"in the order asked, each once, and no row for an id with no record. A record is the registry "+
			"copy GET /api/v2/agents lists (whatever its age), an event the session wrote, a message targeted at it, "+
			"a message or comment delivery to it, a file or image of its conversation, or an ask it follows; title "+
			"is the registry copy's, null where that copy lists the session with none or does not list it. "+limitedMembersKnownText+" "+
			"limit 1 to %d (default %d, so one page holds the whole batch) and "+
			"offset; {items, total, limit, offset}, total the sessions found. No id, more than %d, a value that is "+
			"no session id, or one longer than %d bytes, the longest session id a reference in text names, is 400 "+
			"INVALID_QUERY naming the parameter. Every authenticated caller reads it. A session the caller may not "+
			"see gets no row, as one with no record.", contracts.KnownSessionsMax, contracts.KnownSessionsMax,
			contracts.KnownSessionsMax, contracts.KnownSessionsMax, core.KnownSessionIDMax),
		Handler:  (&Server{Server: s}).listKnownSessionsV2,
		Resource: "known-sessions", Kind: routing.KindCollection,
		Query:    knownSessionsV2Query{},
		List:     routing.ListBounds{Default: contracts.KnownSessionsMax, Max: contracts.KnownSessionsMax},
		Shape:    core.RouteShape{Status: http.StatusOK, Response: core.Page[KnownSession]{}},
		Refusals: core.ListRefusals(apicode.Refusal{Condition: apicode.KnownSessionIDsInvalid, Code: apicode.InvalidQuery}),
	}
})
