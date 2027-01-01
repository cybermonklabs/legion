package issues

import (
	"fmt"
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/documentkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/handoffs/bodies", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Read:  core.ReadNoHistory,
		Description: fmt.Sprintf("The bodies of the issue's handoffs ?ids= names, comma-separated, 1 to %[1]d whole uuids, in "+
			"one answer: {bodies: [{id, body}], left: [id]}. bodies holds one entry for each id answered, in the order "+
			"asked, body the text as stored, or null for an id that is no handoff of this issue, another issue's handoff "+
			"included. The answer adds each entry's size as sent to a count - its body as a JSON string, each <, > and & "+
			"written as six bytes, and its field_trees where it carries them - and stops before the first entry that would "+
			"take the count past %[2]d bytes: that id and each id after it are left, in the order asked, for a later "+
			"request. The first id asked is always answered whole, whatever its size. With Dispatch-Trees: 1 each entry "+
			"also carries field_trees, the tree of each text its card draws, as GET /api/v2/handoffs/{id} carries them, "+
			"counted beside its body; the first entry carries its trees whatever their size, and a later entry whose body "+
			"and trees together would pass the limit is left, with each id after it. Refusals, in this order: ids absent, "+
			"empty or given twice, an empty id, or an id asked twice, 400 INVALID_QUERY; more than %[1]d ids, 400 "+
			"INVALID_QUERY; an id that is not a uuid, 400 HANDOFF_ID_INPUT; a key no issue has, 404 ISSUE_NOT_FOUND. A "+
			"closed issue's read too. The route writes nothing, and reads the issue and the bodies in one read-only transaction.",
			contracts.HandoffBodiesMaxIDs, contracts.HandoffBodiesMaxBytes),
		Handler:  (&Server{Server: s}).getHandoffBodiesV2,
		Resource: "bodies", Kind: routing.KindReport,
		Query: handoffBodiesV2Query{},
		Shape: core.RouteShape{Status: http.StatusOK, Response: handoffBodies{}},
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, documentkit.IssueMissingRefusal,
			{Condition: apicode.HandoffBodiesIDsInvalid, Code: apicode.InvalidQuery},
			{Condition: apicode.HandoffBodiesIDMalformed, Code: apicode.HandoffIDInput},
		},
		RefusalForm: routing.RefusalProblem,
	}
})
