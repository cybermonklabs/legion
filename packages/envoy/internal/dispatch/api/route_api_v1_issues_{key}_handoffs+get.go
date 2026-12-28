package api

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type handoffHistoryQuery struct {
	Order  string `query:"order" enum:"activity"`
	Limit  int    `query:"limit"`
	Before string `query:"before"`
}

var _ = declareRoute(routeDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/issues/{key}/handoffs",
	Caller:  callerRule{Kind: callerSignedIn},
	Sight:   sightPath,
	Description: "List an issue's handoffs, newest first, each {id, issue_key, phase, version, author, created_at, check_states_serial?, step_session?} without its body, check_states_serial only where a handoff another release wrote stores one: this build stores none, so the member is absent from every handoff it writes, and step_session only where the handoff stores one (a handoff the issue's own Legion daemon wrote for a step, naming the step's session); a closed issue's read too. " +
		fmt.Sprintf("?order=activity answers a page {handoffs, before, remaining}, newest created_at first and larger id first at equal times. limit is 1 to %d (default %d). before is the last position, a UTC timestamp with six fractional digits and Z followed by a comma and lowercase UUID. Pass it as ?before= to continue. remaining counts the versions after the page, and before is null at the end. Without order, the original list is returned and limit and before must be absent. An invalid page query is 400 INVALID_QUERY.", contracts.MaxThreadPageLimit, contracts.DefaultThreadPageLimit),
	Handler:   (*server).listHandoffs,
	Successor: successorIs(http.MethodGet, "/issues/{key}/handoffs"),
	Read:      readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape: routeShape{
		Status: http.StatusOK, Response: []model.HandoffSummary{}, Params: handoffHistoryQuery{},
		Also: []routeAnswer{{Status: http.StatusOK, Body: handoffHistoryPage{}}},
	},
})
