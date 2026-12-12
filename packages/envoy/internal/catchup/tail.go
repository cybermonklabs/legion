package catchup

import (
	"context"

	"github.com/nats-io/nats.go/micro"

	"github.com/sjawhar/envoy/listenerwire"
)

// serveTail is the tail endpoint, the check a library makes on each connect and reconnect and at
// its heartbeat: it answers the identity of ENVOY_MAILBOXES from its stream metadata, its tail L and
// the service's time read just before that capture (captureTail), and makes no reader, so a context
// already current costs a tail comparison alone. A capture that fails is answered unavailable.
func (s *Service) serveTail(ctx context.Context, req micro.Request, request listenerwire.CatchupTailRequest) (listenerwire.CatchupTailAnswer, bool) {
	if _, _, ok := sessionContext(req.Subject(), listenerwire.CatchupVerbTail); !ok {
		return listenerwire.CatchupTailAnswer{RequestID: request.RequestID, Refusal: &listenerwire.CatchupRefusal{Code: listenerwire.CatchupRefusalBadRequest}}, true
	}
	captureCtx, cancel := context.WithTimeout(ctx, requestWait)
	defer cancel()
	taken, err := s.captureTail(captureCtx)
	if err != nil {
		s.logger.Warn("catch-up answered a tail check unavailable", "subject", req.Subject(), "request_id", request.RequestID, "error", err)
		return listenerwire.CatchupTailAnswer{RequestID: request.RequestID, Refusal: unavailableRefusal()}, true
	}
	return listenerwire.CatchupTailAnswer{
		RequestID: request.RequestID,
		Result:    &listenerwire.CatchupTailResult{MailboxStreamID: taken.identity, TailSeq: taken.tail, TailAt: taken.at},
	}, true
}
