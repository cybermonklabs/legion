package issues

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/documentkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/issues/{key}/handoffs/{phase}/latest",
	Caller:      routing.Caller{Kind: routing.CallerSignedIn},
	Sight:       routing.SightPath,
	Description: "The newest handoff of one phase of an issue with its body, the text as stored, check_states_serial only where a handoff another release wrote stores one: this build stores none, so the member is absent from every handoff it writes, and step_session where the handoff stores one (a handoff the issue's own Legion daemon wrote for a step, naming the step's session); 404 HANDOFF_NOT_FOUND when the phase has none. A closed issue's read too.",
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).getLatestHandoff(arg0, arg1)
	},
	Successor: core.DeletedFor(http.MethodGet, "/issues/{key}/handoffs?phase={phase}&sort=-version&limit=1&include=body"),
	Read:      routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
	Shape:     core.RouteShape{Status: http.StatusOK, Response: documentkit.HandoffRead{}},
})
