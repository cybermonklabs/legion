package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/cireconcile"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/ci-reconcile-passes", Auth: authAny, Versions: onlyV2,
		Read: declaredRead("GET /api/v1/ci-reconcile/passes"),
		Description: "The CI reconcile passes that started within from and to, RFC3339, from inclusive and to " +
			"exclusive, newest first; from defaults to 24 hours before to, or before now where to is absent, and an " +
			"absent to sets no end, so a request naming neither reads every pass from 24 hours ago on, and a from not " +
			"before to is 400 INVALID_QUERY. Rows are kept for 48 " +
			"hours and pruned by the pass that ends. Each pass is the server process that ran it (instance) and " +
			"what it did (counts: rest_requests, the GitHub requests it sent; records, the CI records it changed; " +
			"heads, the heads it read from GitHub whole; heads_known, the open pull request heads it took up: " +
			"those an event left unread for CI, and beside a listener that writes no webhook mark, where the " +
			"process knows which listener ran in the last hour, every open head, stamped or not); counts is " +
			"null until the pass ends. state is running, complete, deadline (its own five-minute bound cut it " +
			"short), rate_limit (a shared GitHub limit ended it), cancelled (its process shut down under it) or " +
			"ended_without_completing, a pass whose process died before it could record its end: a pass with no end " +
			"reads running only while its process is live, the lease is held and it is the newest pass of all, " +
			"inside the window or not. limit 1 to 200 (default 50) and offset.",
		Handler:  s.listCIReconcilePassesV2,
		Resource: "ci-reconcile-passes", Kind: kindCollection, TimeFields: []string{"started_at"},
		Query:    ciReconcilePassesV2Query{},
		Shape:    routeShape{Status: http.StatusOK, Response: page[cireconcile.PassRecord]{}},
		Refusals: listRefusals(),
	}
})
