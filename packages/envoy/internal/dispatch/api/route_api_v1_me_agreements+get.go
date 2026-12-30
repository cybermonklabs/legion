package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/me/agreements",
	Caller:      core.CallerRule{Kind: core.CallerPersonForAPI},
	Sight:       core.SightUntilPrivateForAPI,
	Description: "List the caller's agree marks, newest first. Each row gives the ask, the marked answer's event ID and time, and the mark's time. Current stays true through consecutive same-value writes. Change gives the event ID, time and actor of the first answer that superseded the marked answer. If an agent made the mark, through_token names its session and, for a personal token, its token_name. The ask filter takes a comma-separated list of at most 200 ask IDs. Page with limit (1 to 200, default 50) and offset. {rows, total, limit, offset}.",
	Handler: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&server{Server: apiMoveServer}).listMyAgreements(arg0, arg1)
	},
	Read:  core.ReadEntry{Writes: core.ReadWritesNothingForAPI, AsOf: core.AsOfNoHistoryForAPI},
	Shape: core.RouteShape{Status: http.StatusOK, Response: model.MyAgreementsResponse{}, Params: myAgreementsQuery{}},
})
