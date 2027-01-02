// Package knownsessions declares the read that says which of the sessions it is asked about Dispatch
// holds a record of. Package access of internal/dispatch/api holds the handler (KnownSessionOperations)
// and the statement.
package knownsessions

import (
	"fmt"
	"net/http"
	"slices"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/platform/resource"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// Operations is the module's set.
var Operations = routing.NewSet("knownsessions", routing.Policy{})

var List = routing.Declare(Operations, routing.Operation[ListInput, ListAnswer]{
	Huma: huma.Operation{
		Method: http.MethodGet,
		Path:   "/known-sessions",
		Description: fmt.Sprintf("Which of the sessions the repeated id parameter names (1 to %d session ids) "+
			"Dispatch holds any record of, so a page links a dispatch://agent/<session "+
			"id> reference only where that conversation exists, an ended session's included, "+
			"in the order asked, each once, and no row for an id with no record. A record is the registry "+
			"copy GET /api/v2/agents lists (whatever its age), an event the session wrote, a message targeted at it, "+
			"a message or comment delivery to it, a file or image of its conversation, or an ask it follows; title "+
			"is the registry copy's, null where that copy lists the session with none or does not list it. "+
			"limit 1 to %d (default %d, so one page holds the whole batch) and "+
			"offset; {items, total, limit, offset}, total the sessions found. No id, more than %d, a value that is "+
			"no session id, or one longer than %d bytes, the longest session id a reference in text names, is 400 "+
			"INVALID_QUERY naming the parameter. Every authenticated caller reads it. A session the caller may not "+
			"see gets no row, as one with no record.", contracts.KnownSessionsMax, contracts.KnownSessionsMax,
			contracts.KnownSessionsMax, contracts.KnownSessionsMax, text.MaxTargetBytes),
	},
	Policy: routing.Policy{
		Resource: "known-sessions",
		Kind:     routing.KindCollection,
		Caller:   routing.Caller{Kind: routing.CallerSignedIn},
		Versions: routing.OnlyV2,
		Sight:    routing.SightOpenOnly,
		Read:     routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
		List:     routing.ListBounds{Default: contracts.KnownSessionsMax, Max: contracts.KnownSessionsMax},
		Refusals: append(slices.Clone(resource.DecodedOffsetRefusals),
			apicode.Refusal{Condition: apicode.KnownSessionIDsInvalid, Code: apicode.InvalidQuery}),
	},
})

type ListInput struct {
	routing.Chain
	Limit  int      `query:"limit" minimum:"1" maximum:"100" default:"100"`
	Offset int      `query:"offset" minimum:"0"`
	ID     []string `query:"id,explode"`
}

type ListAnswer struct {
	Body dispatchwire.Page[KnownSession]
}

type KnownSession struct {
	SessionID string  `json:"session_id"`
	Title     *string `json:"title"`
}
