package catchup

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire"
)

// budgetOperationWait bounds one charge, its reads, writes and retries included: one not done by
// then is answered unavailable.
const budgetOperationWait = 10 * time.Second

// serveCharge is the charge endpoint, envoy.catchup.v1.charge.session.<sid>.<ctx>: each request
// takes one message from the sender budget (senderbudget.Budget.Charge), so a request sent again
// after a lost answer is charged again. The sender is the request subject's session, which the
// session account's permissions fix to the caller's own, and never a session the body names. Before
// it charges, it reads the session's cohort record through the reader context admission reads it
// through (readProfile), and answers the refusal admission gives that session's registration, with
// no fallback and nothing written: transfer_pending for a session whose verified current profile is
// legacy, and unavailable with a retry for a history read that fails or cannot be verified. The
// source is the request's, so a message whose source is not agent is answered uncounted, as a zero
// rate answers every one. A sender whose budget is empty is answered unavailable with the reason
// sender_rate_limited and the wait until the budget holds one message again, and nothing is
// written; a charge whose reads or writes fail or do not end within budgetOperationWait is answered
// unavailable.
func (s *Service) serveCharge(ctx context.Context, req *bus.ServiceRequest, request listenerwire.CatchupChargeRequest) (listenerwire.CatchupChargeAnswer, bool) {
	refuse := func(refusal *listenerwire.CatchupRefusal) (listenerwire.CatchupChargeAnswer, bool) {
		return listenerwire.CatchupChargeAnswer{RequestID: request.RequestID, Refusal: refusal}, true
	}
	sid, _, ok := sessionContext(req.Subject(), listenerwire.CatchupVerbCharge)
	if !ok {
		return refuse(badRequest())
	}
	ctx, cancel := context.WithTimeout(ctx, budgetOperationWait)
	defer cancel()
	reading, err := s.readProfile(ctx, sid)
	if err == nil {
		_, err = reading.admission()
	}
	if err != nil {
		return refuse(s.operationRefusal(err, req.Subject(), request.RequestID))
	}
	charge, err := s.budget.Charge(ctx, sid, request.Source)
	switch {
	case err != nil:
		s.logger.Warn("catch-up answered a charge unavailable: its reads or writes of the sender budget failed", "subject", req.Subject(), "request_id", request.RequestID, "error", err)
		return refuse(unavailableRefusal())
	case charge.Limited:
		retry := retryAfterMs(charge.RetryAfter)
		return refuse(&listenerwire.CatchupRefusal{Code: listenerwire.CatchupRefusalUnavailable, RetryAfterMs: &retry, Reason: listenerwire.CatchupReasonSenderRateLimited})
	}
	return listenerwire.CatchupChargeAnswer{RequestID: request.RequestID, Result: &listenerwire.CatchupChargeResult{Counted: charge.Counted}}, true
}

// retryAfterMs is wait as a refusal's retry_after_ms: its whole milliseconds, rounded up, and at
// least 1, since 0 would invite a retry the budget would refuse again.
func retryAfterMs(wait time.Duration) uint64 {
	return uint64(max((wait+time.Millisecond-1)/time.Millisecond, 1))
}
