package catchup

import (
	"context"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire"
)

// serveTail is the tail endpoint, the check a library makes on each connect and reconnect and at
// its heartbeat. It reads the context's record in force first (contextStateOf): a context subject
// whose record in force is a retirement is refused retired, naming that retirement's sequence, and
// one that holds no record in force unknown, so the library registers the context again and
// reports its gap. A registered context is answered the identity of ENVOY_MAILBOXES from its stream
// metadata, its tail L and the service's time read just before that capture (captureTail). Before
// the answer, the check reads by leader-routed reads the oldest data item the context owes under
// that capture, for the oldest-owed gauge (observeOwed), and makes no reader, so a context already
// current costs a tail comparison and those reads alone. A read that fails is answered
// unavailable; a failed read of what the context owes is logged and changes no answer.
func (s *Service) serveTail(ctx context.Context, req *bus.ServiceRequest, request listenerwire.CatchupTailRequest) (listenerwire.CatchupTailAnswer, bool) {
	refuse := func(refusal *listenerwire.CatchupRefusal) (listenerwire.CatchupTailAnswer, bool) {
		return listenerwire.CatchupTailAnswer{RequestID: request.RequestID, Refusal: refusal}, true
	}
	sid, cid, ok := sessionContext(req.Subject(), listenerwire.CatchupVerbTail)
	if !ok {
		return refuse(badRequest())
	}
	captureCtx, cancel := context.WithTimeout(ctx, requestWait)
	defer cancel()
	state, err := s.contextStateOf(captureCtx, sid, cid)
	if err == nil {
		err = state.refusal()
	}
	if err != nil {
		return refuse(s.readRefusal(err, req.Subject(), request.RequestID))
	}
	taken, err := s.captureTail(captureCtx)
	if err != nil {
		s.logger.Warn("catch-up answered a tail check unavailable", "subject", req.Subject(), "request_id", request.RequestID, "error", err)
		return refuse(unavailableRefusal())
	}
	s.observeOwed(captureCtx, sid, cid, request.RequestID, state, taken)
	return listenerwire.CatchupTailAnswer{
		RequestID: request.RequestID,
		Result:    &listenerwire.CatchupTailResult{MailboxStreamID: taken.identity, TailSeq: taken.tail, TailAt: taken.at},
	}, true
}
