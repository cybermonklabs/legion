package api

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/reference-reads", Caller: callerRule{Kind: callerSignedIn},
		// Each member runs its single read's own layers, the sight gate among them
		// (referenceReadsMux, routeLayers), so the batch is held member by member.
		Sight: sightFiltered,
		Read: readEntry{Writes: readWritesNothing, AsOf: asOfMemberReads,
			WriteNote: "Writes nothing itself: each read runs the single read it names, whose own route " +
				"states what that read writes."},
		Description: fmt.Sprintf("The single reads of many records in one request, each answered as its own route "+
			"answers it the same caller: read=<path and query of a single read under /api/v1> once per read, at most %d "+
			"of them, each one of %s. One member per read in the request's order (a read named twice answered twice): "+
			"read as the request wrote it, status the status that single read answers, and body the JSON body it "+
			"answers, its refusal's included, written by that route's own layers and handler, so a member withholds "+
			"what the single read withholds and nothing more; retry_after is the Retry-After that answer carries, in "+
			"whole seconds as the route wrote it, absent where it carries none, and no other header is carried. A "+
			"read naming any other route, or no route, is that member's 400 INVALID_QUERY, and every other member is "+
			"answered. The reads run at most %d at a time. A "+
			"caller who is not signed in is refused the whole request, as each single read refuses them, before any "+
			"read runs. A request that names no read at all is 400 INVALID_QUERY, and one that names more than %d is "+
			"400 CAP_EXCEEDED. limit 1 to %d (default %d, so one read of at most the cap is one page) and offset page "+
			"the members; total the count of reads named.",
			referenceTargetsMax, strings.Join(referenceReadRoutes, ", "), referenceReadsAtOnce,
			referenceTargetsMax, referenceTargetsMax, referenceTargetsMax) + " " + asOfMemberReadsDescription,
		Handler:  s.listReferenceReads,
		Resource: "reference-reads", Kind: kindCollection,
		Query: referenceReadsQuery{},
		List:  listBounds{Default: referenceTargetsMax, Max: referenceTargetsMax},
		Shape: routeShape{Status: http.StatusOK, Response: page[referenceRead]{}},
		Refusals: listRefusals(
			apicode.Refusal{Condition: apicode.ReferenceReadsUnnamed, Code: apicode.InvalidQuery},
			valuePastBoundRefusal,
		),
	}
})
