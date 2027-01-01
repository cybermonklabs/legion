package asks

import (
	"net/http"

	apiaccess "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	askroutes "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks/routes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/ownerrule"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/me/agreements",
	Caller:      routing.Caller{Kind: routing.CallerPerson},
	Sight:       routing.SightOpenOnly,
	OwnerRules:  []ownerrule.Rule{store.OwnerReadsOwnAgreementTokenNames},
	Description: "The caller's own agree marks, newest mark first: each row names the marked answer by its ask and answer_event_id, with the answer's at, when the mark's maker marked it, whether it is still the ask's current answer, change, the first answer the ask took after it (its answer_event_id, at and the actor that gave it), absent while it took none, and through_token, the agent that made the mark, a personal token or a signed-in session (its session, and token_name for a personal token), absent on a mark made in the browser: only a mark without through_token is the person's own agreement. ask narrows the list to one comma list of at most 200 ask ids; pages with limit (1-200, default 50) and offset; {rows, total, limit, offset}. A row of a project that the caller does not read is left out, of total too.",
	Handler:     askRoute((*askroutes.Routes).ListMyAgreements),
	Read:        routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
	Shape:       core.RouteShape{Status: http.StatusOK, Response: model.MyAgreementsResponse{}, Params: apiaccess.MyAgreementsQuery{}},
})
