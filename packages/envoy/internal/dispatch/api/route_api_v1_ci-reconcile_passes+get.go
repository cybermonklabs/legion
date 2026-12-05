package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/cireconcile"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/ci-reconcile/passes",
	Caller:      callerRule{Kind: callerSignedIn},
	Description: "The CI reconcile passes of the last 24 hours, newest first: each one's id, the server process that ran it, when it started and ended, and what it did (rest_requests, the GitHub requests it sent; records, the CI records it changed; heads, the heads it read from GitHub whole; heads_known, the open pull request heads it took up: those an event left unread for CI, and beside a listener that writes no webhook mark, where the process knows which listener ran in the last hour, every open head, stamped or not). The counts are null until the pass ends. state is running, complete, deadline (its own five-minute bound cut it short), rate_limit (a shared GitHub limit ended it), cancelled (its process shut down under it) or ended_without_completing, which is a pass whose process died before it could record its end. Rows are kept for 48 hours and pruned by the pass that ends.",
	Handler:     (*server).listCIReconcilePasses,
	Successor:   successorIs(http.MethodGet, "/ci-reconcile-passes"),
	Read:        readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape:       routeShape{Status: http.StatusOK, Response: []cireconcile.PassRecord{}},
})
