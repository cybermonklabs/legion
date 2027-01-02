package issues

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Going: goingapi.Declared{
			Row:     "Change the links of",
			Lead:    "Link two parts of the issue that already exist, such as a lens and the earlier lens that triggered it, or a requirement and the constraint that bounds it",
			Records: map[string]string{"id": "GET /lenses?on=dispatch://{key}", "to": "GET /lenses?on=dispatch://{key}", "from": "GET /lenses?on=dispatch://{key}"}, Example: "mark the rollout lens as triggered by the security lens",
			Words: map[string]string{"id": "part", "kind": "kind", "action": "action", "to": "target", "from": "earlier target"},
		},

		Method: http.MethodPost, Pattern: "/issues/{key}/nodes/{id}/pointers", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Description: "Link one existing part of the issue to another by one pointer out of the node {id} names {kind, action, to, " +
			"from?}: append, retract or retarget it. kind is " +
			"has_kind (a lens to its lens_kind, to and a retarget's from being lens_kind ids), triggered_by (a lens to a lens " +
			"of the issue invoked before it), constrained_by (a requirement block to a constraint of the issue or of the " +
			"catalogue) or prevented_by (a risk to a check block of any issue of the issue's project). append asserts a " +
			"pointer at to, retract retracts the one at to, and retarget moves the one at from to to in one write. " + nodeIDText +
			"A far end of a type its kind does not allow, a prevented_by at a check of another project or of a retired " +
			"document, a triggered_by at the lens itself or at a lens not invoked before it, a has_kind at an id no lens_kind " +
			"node holds, and a write that leaves a lens with no kind are 400 INVALID_POINTER. A second has_kind, and a " +
			"retarget of a pre-mortem lens's has_kind away from pre-mortem, are 409 POINTER_ALREADY_ASSERTED, one body " +
			"whatever hangs under the lens. A retraction or a retarget of a pointer the node does not hold, a node or a far " +
			"end the caller may not see, and a far end that is gone are 404 NOT_FOUND, as one that does not exist; a gone node " +
			"{id} is 409 NODE_GONE, naming it. part_of, any other kind or action, no to, and a from with an action other than " +
			"retarget are 400 POINTER_INPUT. " +
			core.BlockIndexOwedDescription("A node {id}, a to or a from that is a block", core.BlockIndexOwedResolved) +
			". A node {id} that stands on a deleted document is 410 ARTIFACT_DELETED, naming who deleted the document and " +
			"when. An issue that does not exist, and one the caller may not see, are the same 404 ISSUE_NOT_FOUND. A refused " +
			"write stores nothing, and the write appends no event. Answers 200 {node, kind, action, to, from}, each end with " +
			"its address, kind, state and visibility, from null but for a retarget.",
		Handler:  (&Server{Server: s}).writePointerV2,
		Resource: "pointers", Kind: routing.KindCollection,
		Body:  routing.RequestBody{Kind: routing.BodyJSON, Type: pointerInput{}},
		Shape: core.RouteShape{Status: http.StatusOK, Response: pointerWritten{}},
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathIssue,
		WithholdsStoredSuccess: func(r *http.Request, stored []byte) (bool, error) {
			return withholdsStoredPointer(s, r, stored)
		},
		IDs: &nodeIDRoute,
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.OwnerBusyRefusal, core.DocumentDeletedRefusal, documentkit.IssueMissingRefusal,
			{Condition: apicode.PointerInputInvalid, Code: apicode.PointerInput},
			nodeMissingRefusal, writtenNodeGoneRefusal, nodeBlockIndexOwedRefusal, pointerRuleRefusal,
			{Condition: apicode.PointerAlreadyStands, Code: apicode.PointerAlreadyAsserted},
		},
		RefusalForm: routing.RefusalProblem,
	}
})
