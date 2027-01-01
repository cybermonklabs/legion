package legion

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/documentkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/handoffs/{id}",
	Caller:      routing.Caller{Kind: routing.CallerSignedIn},
	Sight:       routing.SightOpenOnly,
	Description: "One handoff by id with its body, the text as stored, check_states_serial only where a handoff another release wrote stores one: this build stores none, so the member is absent from every handoff it writes, and step_session where the handoff stores one (a handoff the issue's own Legion daemon wrote for a step, naming the step's session); 404 HANDOFF_NOT_FOUND when there is none or the caller cannot see its issue, 400 HANDOFF_ID_INPUT for an id that is not a uuid.",
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).getHandoff(arg0, arg1)
	},
	Successor: core.SuccessorIs(http.MethodGet, "/handoffs/{id}"),
	ID:        &routing.IDRoute{Reason: "a handoff id: one phase's record on an issue"},
	Read:      routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
	Shape:     core.RouteShape{Status: http.StatusOK, Response: documentkit.HandoffRead{}},
})
