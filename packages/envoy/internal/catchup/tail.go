package catchup

import (
	"context"
	"slices"
	"strconv"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func (s *Service) serveTail(ctx context.Context, req *bus.ServiceRequest, request listenerwire.CatchupTailRequest) (listenerwire.CatchupTailAnswer, bool) {
	refuse := func(refusal *listenerwire.CatchupRefusal) (listenerwire.CatchupTailAnswer, bool) {
		return listenerwire.CatchupTailAnswer{RequestID: request.RequestID, Refusal: refusal}, true
	}
	sid, cid, ok := sessionContext(req.Subject(), listenerwire.CatchupVerbTail)
	if !ok {
		return refuse(badRequest())
	}
	ctx, cancel := context.WithTimeout(ctx, requestWait)
	defer cancel()
	for {
		chain, err := s.readChain(ctx, sid)
		if err != nil {
			return refuse(s.readRefusal(err, req.Subject(), request.RequestID))
		}
		state, err := s.contextStateOf(ctx, sid, cid)
		if err == nil {
			err = state.refusal()
		}
		if err != nil {
			return refuse(s.readRefusal(err, req.Subject(), request.RequestID))
		}
		taken, err := s.captureTail(ctx, s.store)
		if err != nil {
			return refuse(s.readRefusal(err, req.Subject(), request.RequestID))
		}
		if request.Progress != nil {
			if err := s.storeProgress(ctx, sid, cid, taken.identity, chain, native.ProgressReport(*request.Progress)); err != nil {
				return refuse(s.readRefusal(err, req.Subject(), request.RequestID))
			}
		}
		// Only a predecessor's copies are judged by the context's scope, so a chain of live sessions
		// costs no read of the authority parts.
		var scope contextScope
		if slices.ContainsFunc(chain, func(row ChainRow) bool { return row.State != PredecessorLive }) {
			if scope, err = s.authorityScope(ctx, state.head); err != nil {
				return refuse(s.readRefusal(err, req.Subject(), request.RequestID))
			}
		}
		in := &inheritance{sid: sid, cid: cid, identity: taken.identity, tail: taken.tail, requestID: request.RequestID, scope: scope}
		held, err := s.predecessorMail(ctx, in, chain)
		if err != nil {
			return refuse(s.readRefusal(err, req.Subject(), request.RequestID))
		}
		recoveries, err := listenerwire.DecodeRecoveryChain(native.MailboxStream, taken.identity, taken.metadata)
		if err != nil {
			return refuse(s.readRefusal(err, req.Subject(), request.RequestID))
		}
		result := &listenerwire.CatchupTailResult{MailboxStreamID: taken.identity, TailSeq: taken.tail, TailAt: taken.at, PredecessorMail: listenerwire.CatchupPredecessorMail(held)}
		if restore, ok := recoveries.Restore(); ok {
			result.RestoredThrough, err = native.DecodeRestoredThrough(taken.identity, taken.tail, strconv.AppendUint(nil, restore.RestoredThrough, 10))
			if err != nil {
				return refuse(s.readRefusal(err, req.Subject(), request.RequestID))
			}
		}
		current, err := s.captureTail(ctx, s.store)
		if err != nil {
			return refuse(s.readRefusal(err, req.Subject(), request.RequestID))
		}
		if current.identity != taken.identity {
			continue
		}
		s.observeOwed(ctx, sid, cid, request.RequestID, state, taken)
		return listenerwire.CatchupTailAnswer{RequestID: request.RequestID, Result: result}, true
	}
}
