package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:     http.MethodGet,
	Pattern:    "/api/v1/ci-reconcile/passes",
	Caller:     core.CallerRule{Kind: core.CallerSignedInForAPI},
	Sight:      core.SightUntilPrivateForAPI,
	OwnerRules: []store.OwnerRule{store.OwnerReadsCIReconcilePasses},
	Description: "The CI reconcile passes of the last 24 hours, newest first. " +
		"Each row has id, instance, started_at, ended_at, state, and counts. instance is the " +
		"server_processes ID of the process that ran the pass. Pass rows stay for 48 hours, even after that " +
		"process leaves the registry. ended_at and counts are null until the pass records its end. counts " +
		"contains rest_requests, records, heads, and heads_known. The log uses requests for rest_requests and " +
		"heads_unread for heads_known. heads_known counts the open heads whose CI needed a read and that the pass took up. " +
		"State is running, complete, deadline, rate_limit, cancelled, or ended_without_completing. " +
		"If there are no recorded passes in the window, the response is [].",
	Handler: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&server{Server: apiMoveServer}).listCIReconcilePasses(arg0, arg1)
	},
	Successor: core.SuccessorIs(http.MethodGet, "/ci-reconcile-passes"),
	Read:      core.ReadEntry{Writes: core.ReadWritesNothingForAPI, AsOf: core.AsOfNoHistoryForAPI},
	Shape:     core.RouteShape{Status: http.StatusOK, Response: []core.PassRecord{}},
})
