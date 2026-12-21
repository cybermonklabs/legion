package catchup

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/serviceboot"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// The bounds of the work queue (topology.CatchupRequestsStream) and of a run.
const (
	// maxReaders is how many requests one replica runs at once: R1's 32 readers on each replica.
	// The replica takes a request from the durable only with one of them free, so the durable's
	// acknowledgement limit, 32 times the replica count, is never held by a replica that cannot run
	// what it holds.
	maxReaders = 32
	// storeConfirmWait bounds the endpoint's store of a request, its retries included: a store the
	// stream has not confirmed by then is answered unavailable.
	storeConfirmWait = 10 * time.Second
	// storeAttemptWait is how long one store attempt waits for the stream's acknowledgement before
	// the endpoint sends the same store again, under the same Nats-Msg-Id.
	storeAttemptWait = 3 * time.Second
	// retryPause is the pause after a store attempt, or after an answer's publish, that failed at
	// once, as one does while the connection reconnects or the stream elects its leader.
	retryPause = 100 * time.Millisecond
)

// sessionContext is the session and the context that a session verb's request subject,
// envoy.catchup.v1.<verb>.session.<sid>.<ctx>, names, and false for a subject that names no valid
// pair. The session account's permissions fix those two tokens to the caller's own, so they are
// the caller's identity.
func sessionContext(subject string, verb listenerwire.CatchupVerb) (sid, ctx string, ok bool) {
	rest, ok := strings.CutPrefix(subject, native.CatchupPrefix+string(verb)+".session.")
	if !ok {
		return "", "", false
	}
	sid, ctx, found := strings.Cut(rest, ".")
	return sid, ctx, found && native.ValidNativeSessionID(sid) && native.ValidContextID(ctx)
}

// queueSubject is the context's own subject of the work queue, which only the service writes.
func queueSubject(sid, ctx string) string {
	return topology.CatchupRequestsSubjectPrefix + sid + "." + ctx
}

// unavailableRefusal is the unavailable refusal with its one-second retry
// (listenerwire.CatchupUnavailableRetryAfterMs), after which the library asks again under a new
// request id.
func unavailableRefusal() *listenerwire.CatchupRefusal {
	retry := uint64(listenerwire.CatchupUnavailableRetryAfterMs)
	return &listenerwire.CatchupRefusal{Code: listenerwire.CatchupRefusalUnavailable, RetryAfterMs: &retry}
}

// unavailableAnswer is the catch-up answer that refuses requestID as unavailable.
func unavailableAnswer(requestID string) listenerwire.CatchupCatchupAnswer {
	return listenerwire.CatchupCatchupAnswer{RequestID: requestID, Refusal: unavailableRefusal()}
}

// serveCatchup is the catchup endpoint: it stamps the request with its receipt time on the
// service's clock and stores it, with the caller's reply subject, on the context's own subject of
// the work queue (storeRequest), and answers nothing once the stream confirms a fresh store, since
// the replica that runs the request answers on that reply subject. It answers unavailable when the
// stream refuses the store (a full stream, or a context whose subject holds a request already),
// when it answers the store as a duplicate, and when no fresh store is confirmed within
// storeConfirmWait: the endpoint cannot tell which request a duplicate stands for, and a store it
// could not confirm may still land, run and answer too.
func (s *Service) serveCatchup(ctx context.Context, req *bus.ServiceRequest, request listenerwire.CatchupCatchupRequest) (listenerwire.CatchupCatchupAnswer, bool) {
	receivedAt := s.now()
	sid, cid, ok := sessionContext(req.Subject(), listenerwire.CatchupVerbCatchup)
	if !ok {
		return listenerwire.CatchupCatchupAnswer{RequestID: request.RequestID, Refusal: &listenerwire.CatchupRefusal{Code: listenerwire.CatchupRefusalBadRequest}}, true
	}
	data, err := listenerwire.EncodeCatchup(listenerwire.CatchupQueuedRequest{
		SessionID:    sid,
		ContextID:    cid,
		Request:      &request,
		ReplySubject: req.Reply(),
		ReceivedAt:   receivedAt,
	})
	if err != nil {
		// The one part of the record the request body does not hold is the reply subject, which
		// nats-server took from the caller.
		s.logger.Warn("catch-up refused a request whose reply subject a queued request cannot hold", "subject", req.Subject(), "request_id", request.RequestID, "error", err)
		return listenerwire.CatchupCatchupAnswer{RequestID: request.RequestID, Refusal: &listenerwire.CatchupRefusal{Code: listenerwire.CatchupRefusalBadRequest}}, true
	}
	if s.storeRequest(ctx, queueSubject(sid, cid), sid+"."+cid+"."+request.RequestID, data) {
		return listenerwire.CatchupCatchupAnswer{}, false
	}
	return unavailableAnswer(request.RequestID), true
}

// storeRequest stores data on subject of the work queue under the publication id msgID, its
// Nats-Msg-Id (bus.Client.StoreMessage), and reports whether the stream confirmed a fresh store
// within storeConfirmWait of the call. Each attempt waits storeAttemptWait for the stream's
// acknowledgement, and an attempt that times out or fails before the stream answers is sent again
// under the same id. A refusal of the stream (streamRefused), a duplicate answer and the end of the
// wait each report false at once; so does the end of ctx.
func (s *Service) storeRequest(ctx context.Context, subject, msgID string, data []byte) bool {
	ctx, cancel := context.WithTimeout(ctx, storeConfirmWait)
	defer cancel()
	msg := bus.SubjectWrite{Subject: subject, Data: data}
	for {
		attempt, cancelAttempt := context.WithTimeout(ctx, storeAttemptWait)
		ack, err := s.store.StoreMessage(attempt, topology.CatchupRequestsStream, msg, bus.PublicationID(msgID))
		cancelAttempt()
		switch {
		case err == nil && ack.Duplicate:
			s.logger.Info("catch-up answered a request unavailable: the queue answered its store as a duplicate", "subject", subject, "msg_id", msgID)
			return false
		case err == nil:
			return true
		case streamRefused(err):
			s.logger.Info("catch-up answered a request unavailable: the queue refused its store", "subject", subject, "msg_id", msgID, "error", err)
			return false
		}
		if ctx.Err() != nil {
			s.logger.Warn("catch-up answered a request unavailable: no fresh store was confirmed in time", "subject", subject, "msg_id", msgID, "wait", storeConfirmWait, "error", err)
			return false
		}
		if attempt.Err() == nil {
			pause := time.NewTimer(retryPause)
			select {
			case <-pause.C:
			case <-ctx.Done():
				pause.Stop()
			}
		}
	}
}

// streamRefused reports whether err, the error of a stored write, is the stream's refusal of it
// (bus.ErrStreamRefused, bus.ErrStreamFull or bus.ErrDuplicateInProcess): nothing was stored, so
// the write is not sent again.
func streamRefused(err error) bool {
	return errors.Is(err, bus.ErrStreamRefused) || errors.Is(err, bus.ErrStreamFull) || errors.Is(err, bus.ErrDuplicateInProcess)
}

// run is the handler of the queue's consumption (consume): it runs one request the durable
// delivered, on the reader the consumption took for it before its pull (bus.WithSlots), which the
// consumption gives back once run's outcome is sent, so a replica holds no request it cannot run,
// and while every reader is busy a request waits in the stream for any replica with one free.
// While it lasts the consumption keeps the request in progress, every third of the durable's
// AckWait. A request whose receipt time is more than Q (Settings.MaxQueueAge) ago on the service's
// clock is answered unavailable with no read. Every other request runs its reads, an own-mailbox
// read or a merged read, all within D (Settings.ReadBound) of the run's start (read), and the
// answer, its result or the refusal its read met, is published within the minute after they end or
// given up (publishAnswer). Its reader is deleted within that minute, before the answer, since a
// delete is no read. The request is acknowledged once its answer is published or given up
// (bus.Done), and handed back to the durable at once when a stop ends the run before its answer is
// published (handBack), so another replica runs it. A delivery that holds no queued request is
// dropped for good (bus.Poison).
func (s *Service) run(ctx context.Context, delivery bus.Delivery) bus.Outcome {
	// The run ends as Stop begins, as every request's context does, not only at the stop of the
	// consumption, which Stop makes once its endpoints are stopped.
	ctx, cancel := serviceboot.FromStop(ctx, s.stop)
	defer cancel()
	s.activeReaders.Add(1)
	defer s.activeReaders.Add(-1)
	started := time.Now()
	msg := delivery.Message
	queued, err := queuedRequest(msg)
	if err != nil {
		s.logger.Error("catch-up dropped a queued request it cannot read", "subject", msg.Subject, "error", err)
		return bus.Poison("not a catch-up queued request")
	}
	var frames *listenerwire.CatchupFramesResult
	var inherited *listenerwire.CatchupInheritedResult
	var refusal *listenerwire.CatchupRefusal
	id := queuedID(queued)
	var readsEnded time.Time
	if age := s.now().Sub(queued.ReceivedAt); age > s.settings.MaxQueueAge {
		s.logger.Info("catch-up answered a request unavailable: it waited longer than its queue bound", "session", queued.SessionID, "context", queued.ContextID, "request_id", id, "age", age, "bound", s.settings.MaxQueueAge)
		refusal = unavailableRefusal()
		readsEnded = time.Now()
	} else {
		s.hooks.runStarted(ctx, queued)
		deadline := started.Add(s.settings.ReadBound)
		readCtx, cancel := context.WithDeadline(ctx, deadline)
		if queued.Inherited != nil {
			var result native.InheritedReadAnswer
			result, err = s.inherited(readCtx, deadline, queued)
			readsEnded = time.Now()
			converted := listenerwire.CatchupInheritedResult(result)
			inherited = &converted
		} else {
			var result listenerwire.CatchupFramesResult
			var reader *bus.Reader
			result, reader, err = s.read(readCtx, queued)
			readsEnded = time.Now()
			s.closeReader(ctx, reader)
			frames = &result
		}
		cancel()
		if ctx.Err() != nil {
			return s.handBack(queued)
		}
		if err != nil {
			refusal = s.readRefusal(err, msg.Subject, id)
			frames, inherited = nil, nil
		}
	}
	var body []byte
	if queued.Inherited != nil {
		body, err = listenerwire.EncodeCatchup(listenerwire.CatchupInheritedAnswer{RequestID: id, Result: inherited, Refusal: refusal})
	} else {
		body, err = listenerwire.EncodeCatchup(listenerwire.CatchupCatchupAnswer{RequestID: id, Result: frames, Refusal: refusal})
	}
	if err != nil {
		s.logger.Error("catch-up could not encode a request's answer", "request_id", id, "error", err)
		return bus.Done()
	}
	published := s.publishAnswer(ctx, queued, body, readsEnded)
	if !published && ctx.Err() != nil {
		return s.handBack(queued)
	}
	if published {
		s.hooks.answerPublished(ctx, queued)
	}
	return bus.Done()
}

// queuedRequest is the queued request msg holds, refused unless it decodes as one and names the
// session and context of the queue subject it is stored on.
func queuedRequest(msg bus.SubjectMessage) (listenerwire.CatchupQueuedRequest, error) {
	queued, err := listenerwire.DecodeCatchup[listenerwire.CatchupQueuedRequest](msg.Data)
	if err != nil {
		return queued, err
	}
	if want := queueSubject(queued.SessionID, queued.ContextID); msg.Subject != want {
		return queued, fmt.Errorf("a queued request of session %s and context %s is stored on %s, not on its own subject %s", queued.SessionID, queued.ContextID, msg.Subject, want)
	}
	return queued, nil
}

func queuedID(queued listenerwire.CatchupQueuedRequest) string {
	if queued.Inherited != nil {
		return queued.Inherited.Request
	}
	return queued.Request.RequestID
}

// handBack is the outcome of a request a stop ended before its answer was published: handed back
// to the durable at once, unanswered (bus.Retry(0)), so another replica runs it. The consumption
// logs a hand-back that fails to send, and the durable then delivers the request again at its
// AckWait.
func (s *Service) handBack(queued listenerwire.CatchupQueuedRequest) bus.Outcome {
	s.logger.Info("catch-up hands a request back at its stop", "session", queued.SessionID, "context", queued.ContextID, "request_id", queuedID(queued))
	return bus.Retry(0)
}

// publishAnswer publishes answer on the stored reply subject of queued, through the answering
// client, within answerMinute of readsEnded, when the request's reads ended, and reports whether it
// did. Before it, it flushes the storage client, so every frame the run sent has reached the server
// before its answer does. A send that fails, as one does while the connection reconnects, is tried
// again until the minute ends; once a send is taken, one flush confirms it, and a flush that fails
// is logged, never sent again. At the minute's end, or at ctx's end, the answer is given up and
// nothing more is published for the request, since an answer that late can reach the library after
// it counted the attempt lost.
func (s *Service) publishAnswer(ctx context.Context, queued listenerwire.CatchupQueuedRequest, body []byte, readsEnded time.Time) bool {
	within, cancel := context.WithDeadline(ctx, readsEnded.Add(answerMinute))
	defer cancel()
	s.hooks.answerDue(within, queued)
	if within.Err() == nil {
		if err := s.store.Flush(within); err != nil {
			s.logger.Warn("catch-up could not confirm a request's frames before its answer", "session", queued.SessionID, "context", queued.ContextID, "request_id", queuedID(queued), "error", err)
		}
	}
	for {
		if within.Err() != nil {
			if ctx.Err() == nil {
				s.answersGivenUp.Inc()
				s.logger.Warn("catch-up gave up a request's answer at the end of the minute after its reads", "session", queued.SessionID, "context", queued.ContextID, "request_id", queuedID(queued), "bound", answerMinute)
			}
			return false
		}
		err := s.answer.Send(bus.SubjectWrite{Subject: queued.ReplySubject, Data: body})
		if err == nil {
			if err := s.answer.Flush(within); err != nil {
				s.logger.Warn("catch-up could not confirm a request's answer reached NATS", "session", queued.SessionID, "context", queued.ContextID, "request_id", queuedID(queued), "error", err)
			}
			return true
		}
		pause := time.NewTimer(retryPause)
		select {
		case <-pause.C:
		case <-within.Done():
			pause.Stop()
		}
	}
}
