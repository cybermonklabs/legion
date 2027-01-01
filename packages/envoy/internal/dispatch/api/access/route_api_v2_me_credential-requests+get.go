package access

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/me/credential-requests", Caller: routing.Caller{Kind: routing.CallerPerson}, Versions: routing.OnlyV2,
		Sight: routing.SightOpenOnly,
		Read:  s.DeclaredRead("GET /api/v1/credential-requests"),
		Description: "The credential requests waiting on the caller, from the secrets broker, a page at a time: those " +
			"still pending and the expired ones nobody has dismissed, in one list ordered by requested_at, then " +
			"record_id, newest first, or oldest first with `sort=requested_at`. `state` narrows the list to those " +
			"pending or those expired. " + credentialRequestsListedText +
			"limit 0 to 200 (default 50). `next` is the whole address of the next page, and null on the last one; " +
			"only `next` says that the list goes on, since a page can hold fewer requests than limit. A request " +
			"made while a caller reads the list moves none of the others to another page. " +
			"`limit=0` answers no request and in `total` how many there are in `state`, which is exact; `total` is null " +
			"on every other page, because the broker reads that page alone. A page_token that no page of the list " +
			"answered is 400 PAGE_TOKEN_INVALID. Needs the person scope. " +
			BrokerRelayText + ", so a client tells a Dispatch with no broker from one with nothing waiting.",
		Handler:  (&Server{Server: s}).listMyCredentialRequestsV2,
		Resource: "credential-requests", Kind: routing.KindCollection, Key: "{id}",
		Query: myCredentialRequestsV2Query{},
		List:  routing.ListBounds{Default: routing.DefaultListLimit, Max: routing.MaxListLimit, Counts: true},
		Shape: core.RouteShape{
			Status: http.StatusOK, Response: myCredentialRequestsV2{},
			Refusals: BrokerRefusalAnswers(brokerPendingCall, brokerPendingCountCall),
		},
		Refusals: BrokerRefusals([]apicode.Refusal{core.UndeclaredKeyRefusal, core.LimitRefusal},
			brokerPendingCall, brokerPendingCountCall),
		RefusalForm: routing.RefusalProblem,
	}
})
