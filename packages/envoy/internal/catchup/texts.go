package catchup

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contextstate"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// serveTexts answers a context's texts read once the context's admission on this replica takes it
// (admitTexts). After the hold read, the classification and the authority read, each requested
// digest must be covered, by the accepted set and follows of a registered head or of a nonlost
// retired head whose registration resolves, the sixth row's included, or by the accepted set of a
// registration a commit of the last 72 hours named; otherwise the request is refused whole. A
// digest whose text the store no longer holds, or holds as bytes that are not its topic, is listed
// in missing, so one text that is gone refuses none of the others; the second is logged as an
// error naming the digest, since only a fault of the store writes it.
func (s *Service) serveTexts(ctx context.Context, req *bus.ServiceRequest, request listenerwire.CatchupTextsRequest) (listenerwire.CatchupTextsAnswer, bool) {
	refuse := func(refusal *listenerwire.CatchupRefusal) (listenerwire.CatchupTextsAnswer, bool) {
		return listenerwire.CatchupTextsAnswer{RequestID: request.RequestID, Refusal: refusal}, true
	}
	sid, cid, ok := sessionContext(req.Subject(), listenerwire.CatchupVerbTexts)
	if !ok {
		return refuse(badRequest())
	}
	release, err := s.admitTexts(sid, cid)
	if err != nil {
		return refuse(s.unavailableAnswer(err))
	}
	defer release()
	ctx, cancel := context.WithTimeout(ctx, requestWait)
	defer cancel()
	for {
		conn, err := s.finishingPinned()
		if err == nil {
			err = s.refuseContextHold(ctx, conn, sid, cid)
		}
		if err != nil {
			return refuse(s.readRefusal(err, req.Subject(), request.RequestID))
		}
		c, err := s.classify(ctx, conn, sid, cid, "")
		if err != nil {
			return refuse(s.readRefusal(err, req.Subject(), request.RequestID))
		}
		if c.class.Kind == ClassUnavailable {
			return refuse(unavailableRefusal())
		}
		if c.head.value == nil || c.head.value.Lost != "" {
			return refuse(badRequest())
		}
		if _, err := s.authorityScope(ctx, conn, c.head); err != nil {
			return refuse(s.readRefusal(err, req.Subject(), request.RequestID))
		}
		covered := make(map[string]bool)
		if c.class.Kind == ClassRegistered || c.class.Kind == ClassRetired ||
			c.class.Kind == ClassUnknown && c.class.Row == 6 && c.head.value.Status == listenerwire.CatchupStatusRetired {
			for _, digest := range c.head.value.Registration.Accepted {
				covered[digest] = true
			}
			for _, digest := range c.head.value.Follows {
				covered[digest] = true
			}
		}
		if slices.ContainsFunc(request.Digests, func(digest string) bool { return !covered[digest] }) {
			if err := s.recentRegistrationTexts(ctx, conn, c, covered); err != nil {
				return refuse(s.readRefusal(err, req.Subject(), request.RequestID))
			}
		}
		if slices.ContainsFunc(request.Digests, func(digest string) bool { return !covered[digest] }) {
			return refuse(badRequest())
		}
		var result listenerwire.CatchupTextsResult
		for _, digest := range request.Digests {
			subject, err := native.ContextTopicKeySubject(sid, cid, digest)
			if err != nil {
				return refuse(s.readRefusal(err, req.Subject(), request.RequestID))
			}
			msg, held, err := s.keyValue(ctx, conn, contextRecordsStream, subject)
			if err != nil {
				return refuse(s.readRefusal(err, req.Subject(), request.RequestID))
			}
			text, stored := textTopic(msg.Data, digest)
			if held && stored {
				result.Texts = append(result.Texts, text)
				continue
			}
			if held {
				s.logger.Error("catch-up lists in missing a stored topic text that is not its digest's topic", "session", sid, "context", cid, "digest", digest, "subject", req.Subject(), "request_id", request.RequestID)
			}
			result.Missing = append(result.Missing, digest)
		}
		if err := s.readFence(ctx, conn, c.head, readFenceStoredRead); errors.Is(err, errHeadMoved) {
			continue
		} else if err != nil {
			return refuse(s.readRefusal(err, req.Subject(), request.RequestID))
		}
		return listenerwire.CatchupTextsAnswer{RequestID: request.RequestID, Result: &result}, true
	}
}

func (s *Service) recentRegistrationTexts(ctx context.Context, conn *bus.Client, c classification, covered map[string]bool) error {
	if c.head.value != nil && s.now().Sub(c.head.at) > collectionDeleteAge {
		return nil
	}
	_, subject, err := headSubjects(c.head.sid, c.head.cid)
	if err != nil {
		return err
	}
	last, err := conn.LastBySubject(ctx, bus.Stream, subject)
	if errors.Is(err, bus.ErrNoMessage) && c.head.value == nil {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read the last record of %s: %w", subject, err)
	}
	var reducer contextstate.Reducer
	now := s.now()
	for from := uint64(1); from <= last.Sequence; {
		msg, err := conn.NextBySubject(ctx, bus.Stream, subject, from)
		if err != nil {
			return fmt.Errorf("read the records of %s from %d through %d: %w", subject, from, last.Sequence, err)
		}
		from = msg.Sequence + 1
		record, ok, err := headRecordOf(msg, c.epoch.apiPrefix)
		if err != nil {
			return err
		}
		if !ok {
			continue
		}
		if reducer.Apply(listenerwire.CatchupResolutionRecord{Seq: record.seq, Revision: record.revision, Head: record.value}) && now.Sub(record.at) <= collectionDeleteAge {
			for _, digest := range record.value.Registration.Accepted {
				covered[digest] = true
			}
		}
	}
	return nil
}
