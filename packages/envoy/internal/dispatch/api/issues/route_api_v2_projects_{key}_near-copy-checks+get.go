package issues

import (
	"fmt"
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/projects/{key}/near-copy-checks", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Read:  core.ReadNoHistory,
		Description: fmt.Sprintf("List a project's near-copy gate answers, one row for a create the gate "+
			"answered (an external create runs no gate and has none, and a written create whose row could not be "+
			"written has none), recorded when the create was refused or once it "+
			"was written, oldest first: those within from and to on created_at, RFC3339, from inclusive and to "+
			"exclusive (400 INVALID_QUERY when from is not before to). A row written in its create's transaction holds "+
			"that transaction's start as created_at and is seen only once it commits, so a window should end some time "+
			"before now. A row is {id, created_at, project, actor_kind, actor_id, outcome, reason, force, title, "+
			"spec_sha256, parent, issue, candidates, refuse_score, nudge_score, build_commit, read_ms, read_stage}, with "+
			"no spec: GET /api/v2/near-copy-checks/{id} reads one row with it. outcome is refused (nothing was written; "+
			"an issue create the gate refused has this row, written before the answer), forced, nudged, passed or "+
			"not_made, and "+
			"reason bound, failed or unrecorded for not_made and null otherwise; candidates are the issues the gate read "+
			"at or above nudge_score, at most %d, best first; read_ms is how long the create waited on the gate's read, "+
			"in milliseconds, and read_stage the step that read ended in (connect, terms, keys or score), both null on a "+
			"row written before they were recorded. limit 1 to %d (default %d) and offset. "+
			"404 PROJECT_NOT_FOUND for a project that does not exist.",
			graphkit.DuplicateCandidateLimit, graphkit.NearCopyChecksPageMax, graphkit.NearCopyChecksPageMax),
		Handler:  (&Server{Server: s}).listNearCopyChecksV2,
		Resource: "near-copy-checks", Kind: routing.KindCollection, Key: "{id}",
		TimeFields:  []string{"created_at"},
		Query:       nearCopyChecksV2Query{},
		Shape:       core.RouteShape{Status: http.StatusOK, Response: core.Page[model.NearCopyCheck]{}},
		List:        routing.ListBounds{Default: graphkit.NearCopyChecksPageMax, Max: graphkit.NearCopyChecksPageMax},
		Refusals:    core.ListRefusals(core.ProjectMissingRefusal, apicode.Refusal{Condition: apicode.NearCopyCheckWindowInvalid, Code: apicode.InvalidQuery}),
		RefusalForm: routing.RefusalProblem,
	}
})
