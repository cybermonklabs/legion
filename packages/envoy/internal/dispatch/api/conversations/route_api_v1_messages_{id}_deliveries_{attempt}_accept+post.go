package conversations

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodPost,
	Pattern:     "/api/v1/messages/{id}/deliveries/{attempt}/accept",
	Caller:      core.CallerRule{Kind: core.CallerBearerForAPI, Refusal: apicode.AcceptForbidden, Answers: routing.AnswersWithTake},
	Sight:       core.SightPathForAPI,
	Description: "The attempt's session records that it took the message as its user's own turn; the session names itself in actor (403 ACCEPT_FORBIDDEN for another's attempt, and 503 ENVOY_UNAVAILABLE where the Envoy listener does not say whether that session replaced the message's). An attempt the message does not have is 404 MESSAGE_NOT_FOUND, and so is one that is not a positive number of at most 2147483647 (the largest the store holds). One compare-and-set: only a direct message to that session, on no issue, neither a broadcast's copy nor a reply in a broadcast's thread, in a thread whose root targets it (409 ACCEPT_NOT_DIRECT), that a person wrote (409 ACCEPT_NOT_WRITTEN_BY_PERSON), sent as a Send or an Aside (409 ACCEPT_NOT_ASIDE_OR_STEER); only the message's latest attempt (409 ACCEPT_SUPERSEDED), when no attempt of it was accepted before (409 ACCEPT_ALREADY_ACCEPTED), which a person requested (409 ACCEPT_NOT_REQUESTED_BY_PERSON), that person being the message's author (409 ACCEPT_NOT_REQUESTED_BY_AUTHOR), which did not fail (409 ACCEPT_FAILED; a pending, sent or queued attempt is taken). Dispatch accepts a qualifying attempt within one minute of the delivery request. For an older attempt, first_handling and Idempotency-Key must match the listener's record of this attempt's first handoff to this session. Dispatch must verify that handoff occurred within the past minute. " + acceptWaitDescription + "Connected-only deliveries (connected_only) and model or thinking switches expire one minute after the delivery request. Dispatch refuses an older attempt without eligible proof (409 ACCEPT_STALE). Answers the attempt with accepted_at and accepted_as and the message's stored body; leaves the attempt's state to the send, and appends comment.accepted. An attempt a Stop of the session withdrew that passes every check above is 409 ACCEPT_WITHDRAWN.",
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).acceptDelivery(arg0, arg1)
	},
	AuthorizeStoredSuccess: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request, arg2 []byte) ([]byte, bool) {
		return (&Server{Server: s}).admitsStoredTake(arg0, arg1, arg2)
	},
	GoingExempt: core.GoingWriteNoToolYet,
	Successor:   core.SuccessorIs(http.MethodPut, "/messages/{id}/deliveries/{attempt}/state"),
	WriteClass:  core.ScopeSessionForAPI,
	ID:          &core.IdRoute{Kind: "comment", NotFound: apicode.MessageNotFound},
	Shape: core.RouteShape{
		Status: http.StatusOK, Response: core.AcceptedDelivery{}, Request: AcceptDeliveryInput{},
	},
})
