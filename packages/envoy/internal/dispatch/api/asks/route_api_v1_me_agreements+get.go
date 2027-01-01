package asks

import (
	"net/http"

	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/me/agreements",
	Caller:      core.CallerRule{Kind: core.CallerPersonForAPI},
	Sight:       core.SightOpenOnlyForAPI,
	OwnerRules:  []store.OwnerRule{store.OwnerReadsOwnAgreementTokenNames},
	Description: "List the caller's agree marks, newest first. Each row gives the ask, the marked answer's event ID and time, and the mark's time. Current stays true through consecutive same-value writes. Change gives the event ID, time and actor of the first answer that superseded the marked answer. The through_token field shows the agent's session and, for a personal token, its stable token ID and name. A mark without through_token is the person's own agreement. The ask filter takes a comma-separated list of at most 200 ask IDs. Page with limit (1 to 200, default 50) and offset. Returns {rows, total, limit, offset}. A row of a project that the caller does not read is left out, of total too.",
	Handler:     askRoute((*askroutes.Routes).ListMyAgreements),
	Read:        core.ReadEntry{Writes: core.ReadWritesNothingForAPI, AsOf: core.AsOfNoHistoryForAPI},
	Shape:       core.RouteShape{Status: http.StatusOK, Response: model.MyAgreementsResponse{}, Params: apiaccess.MyAgreementsQuery{}},
})
