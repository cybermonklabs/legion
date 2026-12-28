package api

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/issues/{key}/handoffs",
	Caller:      callerRule{Kind: callerSignedIn},
	Sight:       sightPath,
	Description: "List an issue's handoffs, newest first, each {id, issue_key, phase, version, author, created_at, check_states_serial?, step_session?} without its body, check_states_serial only where a handoff another release wrote stores one: this build stores none, so the member is absent from every handoff it writes, and step_session only where the handoff stores one (a handoff the issue's own Legion daemon wrote for a step, naming the step's session); a closed issue's read too.",
	Handler:     (*server).listHandoffs,
	Successor:   successorIs(http.MethodGet, "/issues/{key}/handoffs"),
	Read:        readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape:       routeShape{Status: http.StatusOK, Response: []model.HandoffSummary{}},
})
