package api

import (
	"fmt"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/cireconcile"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/ci-reconcile/passes",
	Caller:  callerRule{Kind: callerSignedIn},
	Sight:   sightUntilPrivate,
	Description: fmt.Sprintf("The CI reconcile passes of the last 24 hours, newest first: each one's id, the server process that ran it, when it started and ended, and what it did (rest_requests, the GitHub requests it sent; records, the CI records it changed; heads, the heads it read from GitHub whole; heads_known, the open pull request heads it took up: those an event left unread for CI, and beside a listener that writes no webhook mark, where the process knows which listener ran in the last %[1]s, every open head, stamped or not). The counts are null until the pass ends. state is running, complete, deadline (its own five-minute bound cut it short), rate_limit (a shared GitHub limit ended it), cancelled (its process shut down under it) or ended_without_completing, which is a pass whose process died before it could record its end. Rows are kept for %[2]d hours and pruned by the pass that ends."+
		" Each row has id, instance, started_at, ended_at, state, and counts. instance is the "+
		"server_processes ID of the process that ran the pass. Pass rows stay for %[2]d hours, even after that "+
		"process leaves the registry. ended_at and counts are null until the pass records its end. counts "+
		"contains rest_requests, records, heads, and heads_known. The log uses requests for rest_requests and "+
		"heads_unread for heads_known. heads_known counts the open heads the pass takes up. A pass can "+
		"include stamped heads if it knows that the listener did not mark records during the last %[1]s. If "+
		"there are no recorded passes in the window, the response is [].",
		intervalInWords(wholeDurationUnits(cireconcile.MarkWindow, time.Hour), "hour"), wholeDurationUnits(cireconcile.PassRetention, time.Hour)),
	Handler:   (*server).listCIReconcilePasses,
	Successor: successorIs(http.MethodGet, "/ci-reconcile-passes"),
	Read:      readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape:     routeShape{Status: http.StatusOK, Response: []cireconcile.PassRecord{}},
})
