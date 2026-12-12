package catchup

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire"
)

// budgetOperationWait bounds one reservation or settle, its reads, writes and retries included:
// one not done by then is answered unavailable.
const budgetOperationWait = 10 * time.Second

// serveReserve is the reserve endpoint, envoy.catchup.v1.reserve.session.<sid>.<ctx>: a
// reservation of the sender budget (senderbudget.Budget.Reserve) for the publication the request
// names, answered with the reservation's instance, which its settle names. The sender is the
// request subject's session, which the session account's permissions fix to the caller's own, and
// never a session the body names. Before it reserves, it reads the session's cohort record through
// the reader context admission reads it through (readProfile), and answers the refusal admission
// gives that session's registration, with no fallback and nothing recorded: transfer_pending for a
// session whose verified current profile is legacy, and unavailable with a retry for a history read
// that fails or cannot be verified. The source is the request's, so a message whose source is not
// agent is answered uncounted, as a zero rate answers every one. A sender whose budget is empty is
// answered unavailable with the reason sender_rate_limited and the wait until the budget holds one
// message again, and nothing is recorded for the publication; a reservation whose reads or writes
// fail or do not end within budgetOperationWait is answered unavailable. A request with no reply
// subject has no one to answer, and is not taken.
func (s *Service) serveReserve(ctx context.Context, req *bus.ServiceRequest, request listenerwire.CatchupReserveRequest) (listenerwire.CatchupReserveAnswer, bool) {
	refuse := func(refusal *listenerwire.CatchupRefusal) (listenerwire.CatchupReserveAnswer, bool) {
		return listenerwire.CatchupReserveAnswer{RequestID: request.RequestID, Refusal: refusal}, true
	}
	sid, _, ok := sessionContext(req.Subject(), listenerwire.CatchupVerbReserve)
	if !ok {
		return refuse(badRequest())
	}
	if req.Reply() == "" {
		return listenerwire.CatchupReserveAnswer{}, false
	}
	ctx, cancel := context.WithTimeout(ctx, budgetOperationWait)
	defer cancel()
	if _, err := s.readProfile(ctx, sid); err != nil {
		return refuse(s.operationRefusal(err, req.Subject(), request.RequestID))
	}
	reservation, err := s.budget.Reserve(ctx, sid, request.PublicationID, request.Source)
	switch {
	case err != nil:
		s.logger.Warn("catch-up answered a reservation unavailable: its reads or writes of the sender budget failed", "subject", req.Subject(), "request_id", request.RequestID, "error", err)
		return refuse(unavailableRefusal())
	case reservation.Limited:
		retry := retryAfterMs(reservation.RetryAfter)
		return refuse(&listenerwire.CatchupRefusal{Code: listenerwire.CatchupRefusalUnavailable, RetryAfterMs: &retry, Reason: listenerwire.CatchupReasonSenderRateLimited})
	}
	return listenerwire.CatchupReserveAnswer{RequestID: request.RequestID, Result: &listenerwire.CatchupReserveResult{Counted: reservation.Counted, Instance: reservation.Instance}}, true
}

// serveSettle is the settle endpoint, envoy.catchup.v1.settle.session.<sid>.<ctx>: the request
// subject's session settles its reservation of the publication the request names, under the
// instance the request names, by what the publish's acknowledgement said
// (senderbudget.Budget.Settle), and is answered whether the charge was given back: a settle of an
// instance the sender's record does not hold open gives nothing back. A settle whose reads or
// writes fail or do not end within budgetOperationWait is answered unavailable. A request with no
// reply subject has no one to answer, and is not taken.
func (s *Service) serveSettle(ctx context.Context, req *bus.ServiceRequest, request listenerwire.CatchupSettleRequest) (listenerwire.CatchupSettleAnswer, bool) {
	refuse := func(refusal *listenerwire.CatchupRefusal) (listenerwire.CatchupSettleAnswer, bool) {
		return listenerwire.CatchupSettleAnswer{RequestID: request.RequestID, Refusal: refusal}, true
	}
	sid, _, ok := sessionContext(req.Subject(), listenerwire.CatchupVerbSettle)
	if !ok {
		return refuse(badRequest())
	}
	if req.Reply() == "" {
		return listenerwire.CatchupSettleAnswer{}, false
	}
	ctx, cancel := context.WithTimeout(ctx, budgetOperationWait)
	defer cancel()
	refunded, err := s.budget.Settle(ctx, sid, request.PublicationID, request.Instance, request.Outcome)
	if err != nil {
		s.logger.Warn("catch-up answered a settle unavailable: its reads or writes of the sender budget failed", "subject", req.Subject(), "request_id", request.RequestID, "error", err)
		return refuse(unavailableRefusal())
	}
	return listenerwire.CatchupSettleAnswer{RequestID: request.RequestID, Result: &listenerwire.CatchupSettleResult{Refunded: refunded}}, true
}

// retryAfterMs is wait as a refusal's retry_after_ms: its whole milliseconds, rounded up, and at
// least 1, since 0 would invite a retry the budget would refuse again.
func retryAfterMs(wait time.Duration) uint64 {
	return uint64(max((wait+time.Millisecond-1)/time.Millisecond, 1))
}
