package legion

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/documentkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/handoffs/{id}", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightOpenOnly,
		Read:  s.DeclaredRead("GET /api/v1/handoffs/{id}"),
		Description: "One handoff by id with its body, the text as stored, check_states_serial only where a " +
			"handoff another release wrote stores one: this build stores none, so the member is absent from every handoff it writes, " +
			"and step_session where the handoff stores one (a handoff the issue's own Legion daemon wrote for a step, naming " +
			"the step's session); " +
			"a closed issue's too. A caller that sent Dispatch-Trees: 1 is also given field_trees: " +
			"the tree a reader is shown of each string the body's card draws, keyed by that string's JSON Pointer into " +
			"the body (/summary, /proof/0), as GET /api/v1/handoffs/{id} gives it. 404 HANDOFF_NOT_FOUND for an id no " +
			"handoff has, and for a handoff of an issue the caller cannot see.",
		Handler:  (&Server{Server: s}).getHandoffV2,
		Resource: "handoffs", Kind: routing.KindItem, Key: "{id}",
		Shape:       core.RouteShape{Status: http.StatusOK, Response: documentkit.HandoffRead{}},
		IDs:         &routing.IDRoute{Reason: "a handoff id: one phase's record on an issue"},
		Refusals:    []apicode.Refusal{core.UndeclaredKeyRefusal, handoffMissingRefusal},
		RefusalForm: routing.RefusalProblem,
	}
})
