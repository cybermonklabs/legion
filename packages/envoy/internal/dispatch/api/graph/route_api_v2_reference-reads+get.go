package graph

import (
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	servedV1Reads := slices.DeleteFunc(slices.Clone(ReferenceReadRoutes), s.Registries().HasEnded)
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/reference-reads", Caller: routing.Caller{Kind: routing.CallerSignedIn},
		Sight: routing.SightFiltered,
		Read: routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfMemberReads,
			WriteNote: "Writes nothing itself: each read runs the single read it names, whose own route " +
				"states what that read writes."},
		VariesOnAsks: true,
		Description: fmt.Sprintf("The single reads of many records in one request, each answered as its own route "+
			"answers it the same caller: read=<path and query of a single read> once per read, at most %d "+
			"of them, each one of %s; GET /api/v2/reference-reads also takes each one of %s, where a query written after "+
			"the path is required: a key whose value stands in braces takes any value but the empty one, and any other key "+
			"takes its value alone. One member per read in the request's order (a read named twice answered twice): "+
			"read as the request wrote it, status the status that single read answers, and body the JSON body it "+
			"answers, its refusal's included in the form of its own version, written by that route's own layers and handler, so a member withholds "+
			"what the single read withholds and nothing more; retry_after is the Retry-After that answer carries, in "+
			"whole seconds as the route wrote it, absent where it carries none, and no other header is carried. A "+
			"read naming any other route, or no route, is that member's 400 INVALID_QUERY, written in the form of "+
			"this route's own version, and every other member is answered. A request that names a read whose route "+
			"has ended is 410 API_ROUTE_ENDED as a whole, and no read runs. The reads run at most %d at a time. A "+
			"caller who is not signed in is refused the whole request, as each single read refuses them, before any "+
			"read runs. A request that names no read at all is 400 INVALID_QUERY, and one that names more than %d is "+
			"400 CAP_EXCEEDED. limit 1 to %d (default %d, so one read of at most the cap is one page) and offset page "+
			"the members; total the count of reads named.",
			graphkit.ReferenceTargetsMax, strings.Join(servedV1Reads, ", "), strings.Join(ReferenceReadNames(), ", "), referenceReadsAtOnce,
			graphkit.ReferenceTargetsMax, graphkit.ReferenceTargetsMax, graphkit.ReferenceTargetsMax) + " " + asOfMemberReadsDescription,
		Handler:  (&Server{Server: s}).ListReferenceReads,
		Resource: "reference-reads", Kind: routing.KindCollection,
		Query: referenceReadsQuery{},
		List:  routing.ListBounds{Default: graphkit.ReferenceTargetsMax, Max: graphkit.ReferenceTargetsMax},
		Shape: core.RouteShape{Status: http.StatusOK, Response: core.Page[ReferenceRead]{}},
		Refusals: core.ListRefusals(
			apicode.Refusal{Condition: apicode.ReferenceReadsUnnamed, Code: apicode.InvalidQuery},
			apicode.Refusal{Condition: apicode.RouteEnded, Code: apicode.APIRouteEnded},
			core.ValuePastBoundRefusal,
		),
	}
})
