package delivery

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/ci-reconcile-passes", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight:      core.SightOpenOnlyForAPI,
		OwnerRules: []store.OwnerRule{store.OwnerReadsCIReconcilePasses},
		Read:       s.DeclaredRead("GET /api/v1/ci-reconcile/passes"),
		Description: "The CI reconcile passes that started within from and to, RFC3339, from inclusive and to " +
			"exclusive, newest first; from defaults to 24 hours before to, or before now where to is absent, and an " +
			"absent to sets no end, so a request naming neither reads every pass from 24 hours ago on, and a from not " +
			"before to is 400 INVALID_QUERY. Rows are kept for 48 " +
			"hours and pruned by the pass that ends. Each pass is the server process that ran it (instance), " +
			"what it did (counts) and where it left the cursor, which is " +
			"where the pass after it takes the order up (cursor); both are " +
			"null until the pass ends. state is running, complete, deadline (its own five-minute bound cut it " +
			"short), rate_limit (a shared GitHub limit ended it), cancelled (its process shut down under it) or " +
			"ended_without_completing, a pass whose process died before it could record its end: a pass with no end " +
			"reads running only while its process is live, the lease is held and it is the newest pass of all, " +
			"inside the window or not. limit 1 to 200 (default 50) and offset.",
		Handler:  (&Server{Server: s}).listCIReconcilePassesV2,
		Resource: "ci-reconcile-passes", Kind: core.KindCollectionForAPI, TimeFields: []string{"started_at"},
		Query:       ciReconcilePassesV2Query{},
		Shape:       core.RouteShape{Status: http.StatusOK, Response: core.Page[core.PassRecord]{}},
		Refusals:    core.ListRefusals(apicode.Refusal{Condition: apicode.CIReconcilePassWindowReversed, Code: apicode.InvalidQuery}),
		RefusalForm: core.RefusalProblem,
	}
})
