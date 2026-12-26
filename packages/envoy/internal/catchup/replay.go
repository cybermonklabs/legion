package catchup

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// serveReplay is the operator's replay, envoy.catchup.v1.replay.operator.<identity>, which the
// session export does not cover, so only an identity whose grant names that subject
// reaches it. It reads the request's context's own mailbox from just after after_seq to a captured
// tail through the catch-up reader, on one of this replica's readers (replay), and publishes each
// item as a catch-up frame of the replay's request id on the context's live subject, marked with
// listenerwire.CatchupReplayHeader naming the operator identity of the subject, so the library gives
// it to its host as a replay. It reads and writes no position, record or queued request, and
// reports no gap, since the operator named the sequence. Once its frames are flushed to the server
// it is answered the read's identity and time, the newest item it found in that mailbox bounded by
// its start and captured stream tail, its last frame, and whether the read bound D ended it. A
// subject that names no operator identity is refused bad_request; a replica with no free reader,
// and a read that fails, answer unavailable.
func (s *Service) serveReplay(ctx context.Context, req *bus.ServiceRequest, request listenerwire.CatchupReplayRequest) (listenerwire.CatchupReplayAnswer, bool) {
	refuse := func(refusal *listenerwire.CatchupRefusal) (listenerwire.CatchupReplayAnswer, bool) {
		return listenerwire.CatchupReplayAnswer{RequestID: request.RequestID, Refusal: refusal}, true
	}
	operator, ok := replayOperator(req.Subject())
	if !ok {
		return refuse(badRequest())
	}
	select {
	case s.readers <- struct{}{}:
	default:
		s.logger.Info("catch-up answered a replay unavailable: every reader of the replica is busy", "operator", operator, "session", request.SessionID, "context", request.ContextID, "request_id", request.RequestID)
		return refuse(unavailableRefusal())
	}
	defer func() { <-s.readers }()
	s.activeReaders.Add(1)
	defer s.activeReaders.Add(-1)
	var opened []*bus.Reader
	readCtx, cancel := context.WithTimeout(askingAgain(ctx), s.settings.ReadBound)
	result, err := s.replay(readCtx, request, operator, &opened)
	cancel()
	s.closeReaders(ctx, opened)
	if err != nil {
		s.logger.Warn("catch-up answered a replay unavailable: its read failed", "operator", operator, "session", request.SessionID, "context", request.ContextID, "request_id", request.RequestID, "error", err)
		return refuse(unavailableRefusal())
	}
	flushCtx, cancel := flushContext(ctx, time.Now().Add(requestWait))
	defer cancel()
	if err := s.flushSending(flushCtx); err != nil {
		s.logger.Warn("catch-up could not confirm a replay's frames before its answer", "operator", operator, "session", request.SessionID, "context", request.ContextID, "request_id", request.RequestID, "error", err)
	}
	s.logger.Info("catch-up replayed a context's mailbox to the operator", "operator", operator, "session", request.SessionID, "context", request.ContextID, "request_id", request.RequestID, "after_seq", request.AfterSeq, "last_frame_seq", result.LastFrameSeq)
	return listenerwire.CatchupReplayAnswer{RequestID: request.RequestID, Result: &result}, true
}

// replay captures ENVOY_MAILBOXES' identity and tail with the service's time (captureTail) and
// sends each item of the context's own mailbox after request's after_seq up to that tail as a
// replay frame of operator on the context's live subject: the own-mailbox read from after_seq that
// the replay is, under the replay's request id, whose frames and identity recapture are
// sendUnderIdentity's, as a catch-up read's are. Each attempt's reader goes to opened, for the
// caller to delete once the replay has returned, so no delete waits within its bound.
func (s *Service) replay(ctx context.Context, request listenerwire.CatchupReplayRequest, operator string, opened *[]*bus.Reader) (listenerwire.CatchupFramesResult, error) {
	live, err := native.SessionLiveSubject(request.SessionID, request.ContextID)
	if err != nil {
		return listenerwire.CatchupFramesResult{}, err
	}
	mailbox, err := native.SessionMailboxSubject(request.SessionID, request.ContextID)
	if err != nil {
		return listenerwire.CatchupFramesResult{}, err
	}
	after := request.AfterSeq
	for {
		taken, err := s.captureTail(ctx, s.store)
		if err != nil {
			return listenerwire.CatchupFramesResult{}, err
		}
		if after > taken.tail {
			return listenerwire.CatchupFramesResult{}, fmt.Errorf("captured mailbox tail %d is below replay start %d", taken.tail, after)
		}
		sent, again, err := s.sendUnderIdentity(ctx, framing{
			request: listenerwire.CatchupQueuedRequest{
				SessionID: request.SessionID,
				ContextID: request.ContextID,
				Request:   &listenerwire.CatchupCatchupRequest{RequestID: request.RequestID, MailboxSeq: &after},
			},
			filter:   mailbox,
			live:     live,
			replay:   operator,
			identity: taken.identity,
			start:    after,
			tail:     taken.tail,
		}, opened)
		if again {
			continue
		}
		if err != nil {
			return listenerwire.CatchupFramesResult{}, err
		}
		return listenerwire.CatchupFramesResult{
			MailboxStreamID: taken.identity,
			TailSeq:         sent.tail,
			TailAt:          taken.at,
			LastFrameSeq:    sent.last,
			BoundEnded:      sent.boundEnded,
		}, nil
	}
}

// replayOperator is the operator identity a replay subject names,
// envoy.catchup.v1.replay.operator.<identity>, and false for a subject that names none: one whose
// identity listenerwire.CatchupReplaySubject does not make that subject of.
func replayOperator(subject string) (string, bool) {
	identity, ok := strings.CutPrefix(subject, native.CatchupPrefix+listenerwire.CatchupReplayVerb+"."+listenerwire.CatchupOperatorKind+".")
	if !ok {
		return "", false
	}
	made, err := listenerwire.CatchupReplaySubject(identity)
	return identity, err == nil && made == subject
}
