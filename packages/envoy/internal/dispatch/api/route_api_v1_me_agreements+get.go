package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/me/agreements",
	Caller:      core.CallerRule{Kind: core.CallerPersonForAPI},
	Sight:       core.SightUntilPrivateForAPI,
	Description: "List the caller's agree marks, newest first. Each row gives the ask, the marked answer's event ID and time, and the mark's time. Current stays true through consecutive same-value writes. Change gives the event ID, time and actor of the first answer that superseded the marked answer. The through_token field shows the agent's session and, for a personal token, its stable token ID and name. The ask filter takes a comma-separated list of at most 200 ask IDs. Page with limit (1 to 200, default 50) and offset. Returns {rows, total, limit, offset}.",
	Handler:     askRoute((*askroutes.Routes).ListMyAgreements),
	Read:        core.ReadEntry{Writes: core.ReadWritesNothingForAPI, AsOf: core.AsOfNoHistoryForAPI},
	Shape:       core.RouteShape{Status: http.StatusOK, Response: model.MyAgreementsResponse{}, Params: myAgreementsQuery{}},
})
