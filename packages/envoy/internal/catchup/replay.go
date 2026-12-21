package catchup

import (
	"context"
	"strings"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// serveReplay is the operator's replay, envoy.catchup.v1.replay.operator.<identity>, which the
// session export does not cover, so only a store-account identity whose grant names that subject
// reaches it. It reads the request's context's own mailbox from just after after_seq to a captured
// tail through the catch-up reader, on one of this replica's readers (replay), and publishes each
// item as a catch-up frame of the replay's request id on the context's live subject, marked with
// listenerwire.CatchupReplayHeader naming the operator identity of the subject, so the library gives
// it to its host as a replay. It reads and writes no position, record or queued request, and
// reports no gap, since the operator named the sequence. Once its frames are flushed to the server
// it is answered the read's result: the identity and tail it captured with the service's time, its
// last frame, and bound_ended when the read reached the read bound D first. A subject that names no
// operator identity is refused bad_request; a replica with no free reader, and a read that fails,
// answer unavailable.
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
	readCtx, cancel := context.WithTimeout(ctx, s.settings.ReadBound)
	result, reader, err := s.replay(readCtx, request, operator)
	cancel()
	s.closeReader(ctx, reader)
	if err != nil {
		s.logger.Warn("catch-up answered a replay unavailable: its read failed", "operator", operator, "session", request.SessionID, "context", request.ContextID, "request_id", request.RequestID, "error", err)
		return refuse(unavailableRefusal())
	}
	flushCtx, cancel := context.WithTimeout(ctx, requestWait)
	defer cancel()
	if err := s.store.Flush(flushCtx); err != nil {
		s.logger.Warn("catch-up could not confirm a replay's frames before its answer", "operator", operator, "session", request.SessionID, "context", request.ContextID, "request_id", request.RequestID, "error", err)
	}
	s.logger.Info("catch-up replayed a context's mailbox to the operator", "operator", operator, "session", request.SessionID, "context", request.ContextID, "request_id", request.RequestID, "after_seq", request.AfterSeq, "last_frame_seq", result.LastFrameSeq)
	return listenerwire.CatchupReplayAnswer{RequestID: request.RequestID, Result: &result}, true
}

// replay captures ENVOY_MAILBOXES' identity and tail with the service's time (captureTail) and
// sends each item of the context's own mailbox after request's after_seq up to that tail as a
// replay frame of operator on the context's live subject (sendFrames): the own-mailbox read from
// after_seq that the replay is, under the replay's request id. It reads the identity again after its
// frames, as a catch-up read does: a replay whose identity changed starts again from a new capture,
// and one whose recapture fails fails. It returns the reader of its last attempt, nil for none,
// for the caller to delete.
func (s *Service) replay(ctx context.Context, request listenerwire.CatchupReplayRequest, operator string) (listenerwire.CatchupFramesResult, *bus.Reader, error) {
	live, err := native.SessionLiveSubject(request.SessionID, request.ContextID)
	if err != nil {
		return listenerwire.CatchupFramesResult{}, nil, err
	}
	mailbox, err := native.SessionMailboxSubject(request.SessionID, request.ContextID)
	if err != nil {
		return listenerwire.CatchupFramesResult{}, nil, err
	}
	after := request.AfterSeq
	for {
		taken, err := s.captureTail(ctx, s.store)
		if err != nil {
			return listenerwire.CatchupFramesResult{}, nil, err
		}
		sent, err := s.sendFrames(ctx, framing{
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
		})
		changed, recaptured := s.identityChanged(ctx, taken.identity)
		if changed {
			s.closeReader(ctx, sent.reader)
			continue
		}
		if err == nil {
			err = recaptured
		}
		if err != nil {
			return listenerwire.CatchupFramesResult{}, sent.reader, err
		}
		return listenerwire.CatchupFramesResult{
			MailboxStreamID: taken.identity,
			TailSeq:         taken.tail,
			TailAt:          taken.at,
			LastFrameSeq:    sent.last,
			BoundEnded:      sent.boundEnded,
		}, sent.reader, nil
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
