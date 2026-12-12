package catchup

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/senderbudget"
	"github.com/sjawhar/envoy/listenerwire"
)

// budgetOperationWait bounds one reservation or settle, its reads, writes and retries included:
// one not done by then is answered unavailable.
const budgetOperationWait = 10 * time.Second

// serveReserve is the reserve endpoint, envoy.catchup.v1.reserve.session.<sid>.<ctx>: a
// reservation of the sender budget (senderbudget.Budget.Reserve) for the publication the request
// names. The sender is the request subject's session, which the session account's permissions fix
// to the caller's own, and never a session the body names; the source is the request's, so a
// message whose source is not agent is answered uncounted, as a zero rate answers every one. A
// sender whose budget is empty is refused rate_limited, retrying once it holds a message again;
// a reservation whose reads or writes fail or do not end within budgetOperationWait is answered
// unavailable. A reservation that dropped the sender's oldest open reservations to keep the record
// within senderbudget.MaxOpenReservations is logged with one warning naming the sender and how
// many, and counted on envoy_catchup_sender_reservations_dropped_total. A request with no reply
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
	reservation, err := s.budget.Reserve(ctx, sid, request.PublicationID, request.Source)
	switch {
	case err != nil:
		s.logger.Warn("catch-up answered a reservation unavailable: its reads or writes of the sender budget failed", "subject", req.Subject(), "request_id", request.RequestID, "error", err)
		return refuse(unavailableRefusal())
	case reservation.Limited:
		retry := retryAfterMs(reservation.RetryAfter)
		return refuse(&listenerwire.CatchupRefusal{Code: listenerwire.CatchupRefusalRateLimited, RetryAfterMs: &retry})
	}
	if reservation.Dropped > 0 {
		s.reservationsDropped.Add(int64(reservation.Dropped))
		s.logger.Warn("catch-up dropped a sender's oldest open reservations, whose charges stay spent, to keep its budget record within its bound",
			"sender", sid, "dropped", reservation.Dropped, "bound", senderbudget.MaxOpenReservations)
	}
	return listenerwire.CatchupReserveAnswer{RequestID: request.RequestID, Result: &listenerwire.CatchupReserveResult{Counted: reservation.Counted}}, true
}

// serveSettle is the settle endpoint, envoy.catchup.v1.settle.session.<sid>.<ctx>: the request
// subject's session settles its reservation for the publication the request names by what the
// publish's acknowledgement said (senderbudget.Budget.Settle), and is answered whether the charge
// was given back. A settle whose reads or writes fail or do not end within budgetOperationWait is
// answered unavailable. A request with no reply subject has no one to answer, and is not taken.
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
	refunded, err := s.budget.Settle(ctx, sid, request.PublicationID, request.Outcome)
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
