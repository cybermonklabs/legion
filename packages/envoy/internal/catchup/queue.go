package catchup

import (
	"cmp"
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
// stream refuses the store (a full stream, or a context whose subject holds a request already,
// which heldSubject then reads), when it answers the store as a duplicate, and when no fresh store
// is confirmed within storeConfirmWait: the endpoint cannot tell which request a duplicate stands
// for, and a store it could not confirm may still land, run and answer too.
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
	if !s.queueRequest(ctx, sid, cid, request.RequestID, data) {
		return unavailableAnswer(request.RequestID), true
	}
	return listenerwire.CatchupCatchupAnswer{}, false
}

// queueRequest stores data, the queued request requestID of context cid of session sid, on the
// context's subject of the work queue (storeRequest), and reports whether the stream confirmed a
// fresh store. A store refused because the subject holds a request already reads that subject
// (heldSubject), and a request the leader lists but cannot read is logged at error with the subject.
func (s *Service) queueRequest(ctx context.Context, sid, cid, requestID string, data []byte) bool {
	subject := queueSubject(sid, cid)
	switch s.storeRequest(ctx, subject, sid+"."+cid+"."+requestID, data) {
	case storeConfirmed:
		return true
	case storeHeld:
		if s.heldSubject(ctx, subject) == heldPersisting {
			s.logger.Error("catch-up answered a request unavailable: the queue's leader lists a request on the context's subject that it cannot read, so the request stays there until the stream's leader moves or the queue is made again",
				"subject", subject, "request_id", requestID)
		}
	}
	return false
}

// storeOutcome is what storeRequest found of its store.
type storeOutcome int

const (
	// storeFailed is a store refused, answered as a duplicate or never confirmed.
	storeFailed storeOutcome = iota
	// storeConfirmed is a fresh store the stream confirmed.
	storeConfirmed
	// storeHeld is a store refused because the subject holds a request already
	// (bus.ErrSubjectHeld).
	storeHeld
)

// storeRequest stores data on subject of the work queue under the publication id msgID, its
// Nats-Msg-Id (bus.Client.StoreMessage), and reports whether the stream confirmed a fresh store
// within storeConfirmWait of the call, and a refusal of a subject that holds a request apart.
// Each attempt waits storeAttemptWait for the stream's acknowledgement, and an attempt that times
// out or fails before the stream answers is sent again under the same id. A refusal of the stream
// (streamRefused), a duplicate answer and the end of the wait each report at once; so does the end
// of ctx.
func (s *Service) storeRequest(ctx context.Context, subject, msgID string, data []byte) storeOutcome {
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
			return storeFailed
		case err == nil:
			return storeConfirmed
		case errors.Is(err, bus.ErrSubjectHeld):
			s.logger.Info("catch-up answered a request unavailable: the context's subject of the queue holds a request", "subject", subject, "msg_id", msgID)
			return storeHeld
		case streamRefused(err):
			s.logger.Info("catch-up answered a request unavailable: the queue refused its store", "subject", subject, "msg_id", msgID, "error", err)
			return storeFailed
		}
		if ctx.Err() != nil {
			s.logger.Warn("catch-up answered a request unavailable: no fresh store was confirmed in time", "subject", subject, "msg_id", msgID, "wait", storeConfirmWait, "error", err)
			return storeFailed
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

// heldOutcome is what heldSubject found of a subject of the queue that holds a request.
type heldOutcome int

const (
	// heldRead is a request one of the leader's two reads found, or a subject the leader no longer
	// lists, its request acknowledged between the refusal and the reads, or a read or listing that
	// failed: nothing to tell.
	heldRead heldOutcome = iota
	// heldPersisting is a request the leader lists and neither read found.
	heldPersisting
)

// heldSubject reads subject of the queue, whose store the stream refused because it holds a
// request, by last-by-subject at the leader of ENVOY_CATCHUP_REQUESTS, and once more on "no
// message". When the leader cannot read a request's record, its age expiry passes over the record
// and its index still counts it, so the context's subject stays held and refuses every next
// request; only a second miss with the subject still listed by the leader's index (StreamStatus) is
// that case, counted reader queue, outcome persisting. A second read that finds the request counts
// healed; a subject no longer listed, whose request was acknowledged between the refusal and the
// reads, counts nothing; a read or a listing that fails counts nothing.
func (s *Service) heldSubject(ctx context.Context, subject string) heldOutcome {
	for read := range 2 {
		_, err := s.store.LastBySubject(ctx, topology.CatchupRequestsStream, subject)
		switch {
		case err == nil && read > 0:
			s.countReadMiss(ReadMissQueue, ReadMissHealed)
			return heldRead
		case err == nil:
			return heldRead
		case !errors.Is(err, bus.ErrNoMessage):
			s.logger.Warn("catch-up could not read the queue's held subject", "subject", subject, "error", err)
			return heldRead
		}
	}
	status, err := s.store.StreamStatus(ctx, topology.CatchupRequestsStream, subject)
	if err != nil {
		s.logger.Warn("catch-up could not list the queue's held subject after two reads found no request", "subject", subject, "error", err)
		return heldRead
	}
	if _, listed := status.Subjects[subject]; !listed {
		return heldRead
	}
	s.countReadMiss(ReadMissQueue, ReadMissPersisting)
	return heldPersisting
}

// askingAgain is ctx for the reads that run under the read bound D alone, a queued request's and the
// operator's replay's: a read of a stream that no leader answers within requestWait is asked again,
// retryPause later, until D ends it (bus.AskAgain). The answer and the deletes of the readers go
// under contexts of their own, which ask nothing again.
func askingAgain(ctx context.Context) context.Context {
	return bus.AskAgain(ctx, requestWait, retryPause)
}

// run is the handler of the queue's consumption (consume): it runs one request the durable
// delivered, on the reader the consumption took for it before its pull (bus.WithSlots), which the
// consumption gives back once run's outcome is sent, so a replica holds no request it cannot run,
// and while every reader is busy a request waits in the stream for any replica with one free.
// While it lasts the consumption keeps the request in progress, every third of the durable's
// AckWait. A request whose receipt time is more than Q (Settings.MaxQueueAge) ago on the service's
// clock is answered unavailable with no read. Every other request runs its reads, an own-mailbox
// read or a merged read, all within D (Settings.ReadBound) of the run's start (read), each asked
// again while no leader answers it (askingAgain), and the answer, its result or the refusal its read
// met, is published within the minute after they end or given up (publishAnswer). Every reader its
// reads opened, one for each attempt an identity change started again, is deleted once they end,
// before the answer, since a delete is no read. The request is acknowledged once its answer is
// published or given up (bus.Done), and handed back to the durable at once when a stop, or a refusal
// of the check made before each send of it (holdStores), keeps its answer from being published
// (handBack), so another replica runs it. A delivery that holds no queued request is dropped for
// good (bus.Poison). A replica that serves nothing, or whose hub check refuses (mayWork), runs
// nothing and hands the delivery back at once, so a serving replica runs it.
func (s *Service) run(ctx context.Context, delivery bus.Delivery) bus.Outcome {
	// The run ends as Stop begins, as every request's context does, not only at the stop of the
	// consumption, which Stop makes once its endpoints are stopped.
	ctx, cancel := serviceboot.FromStop(ctx, s.stop)
	defer cancel()
	if !s.mayWork(ctx) {
		return bus.Retry(0)
	}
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
		readCtx, cancel := context.WithDeadline(askingAgain(ctx), deadline)
		if queued.Inherited != nil {
			var result native.InheritedReadAnswer
			result, err = s.inherited(readCtx, deadline, queued)
			readsEnded = time.Now()
			converted := listenerwire.CatchupInheritedResult(result)
			inherited = &converted
		} else {
			var result listenerwire.CatchupFramesResult
			var opened []*bus.Reader
			result, err = s.read(readCtx, queued, &opened)
			readsEnded = time.Now()
			s.closeReaders(ctx, opened)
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
	switch err = s.publishAnswer(ctx, queued, body, readsEnded); {
	case err == nil:
		s.hooks.answerPublished(ctx, queued)
	case !errors.Is(err, errAnswerGivenUp):
		return s.handBack(queued)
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

// handBack is the outcome of a request whose answer a stop, or a refusal of the hub check or of a
// record's form, kept from being published: handed back to the durable at once, unanswered
// (bus.Retry(0)), so another replica runs it. The consumption logs a hand-back that fails to send,
// and the durable then delivers the request again at its AckWait.
func (s *Service) handBack(queued listenerwire.CatchupQueuedRequest) bus.Outcome {
	s.logger.Info("catch-up hands a request back unanswered", "session", queued.SessionID, "context", queued.ContextID, "request_id", queuedID(queued))
	return bus.Retry(0)
}

// errAnswerGivenUp is publishAnswer's error for an answer whose minute ended before a send took it:
// nobody waits for that answer, so its request is done.
var errAnswerGivenUp = errors.New("the minute for a request's answer ended")

// publishAnswer publishes answer on the stored reply subject of queued within answerMinute, or a
// test's own minute (SetAnswerMinute), of readsEnded, after flushing the sending connections that
// carried its frames. The flush proves each frame reached its sending connection's own server
// before the answer is sent, not that a frame reaches the session's server first; it runs to its
// end within the minute once begun, whatever ctx does (flushContext). A failed send is tried again
// until the minute ends; once a send is taken, one flush confirms it, and a failed flush is
// logged, never sent again. At the minute's end the answer is given up (errAnswerGivenUp), since an
// answer that late can reach the library after it counted the attempt lost. ctx's end and a refusal
// of holdStores or storePermission each end it with their own error, which leaves the request owed.
//
// Before each send it asks holdStores, since a storage connection that has moved to an unfixed server
// can have hidden a record from the reads the answer rests on. That check can wait for a connection,
// and at within's end it answers the verdict before it, so the minute is read again after it, and
// storePermission, which waits for nothing, last.
func (s *Service) publishAnswer(ctx context.Context, queued listenerwire.CatchupQueuedRequest, body []byte, readsEnded time.Time) error {
	minute := cmp.Or(s.hooks.answerMinute, answerMinute)
	within, cancel := context.WithDeadline(ctx, readsEnded.Add(minute))
	defer cancel()
	s.hooks.answerDue(within, queued)
	if within.Err() == nil {
		flushCtx, endFlush := flushContext(within, readsEnded.Add(minute))
		err := s.flushSending(flushCtx)
		endFlush()
		if err != nil {
			s.logger.Warn("catch-up could not confirm a request's frames before its answer", "session", queued.SessionID, "context", queued.ContextID, "request_id", queuedID(queued), "error", err)
		}
	}
	for {
		var held error
		if within.Err() == nil {
			held = s.holdStores(within)
		}
		if within.Err() != nil {
			if err := ctx.Err(); err != nil {
				return err
			}
			s.answersGivenUp.Inc()
			s.logger.Warn("catch-up gave up a request's answer at the end of the minute after its reads", "session", queued.SessionID, "context", queued.ContextID, "request_id", queuedID(queued), "bound", minute)
			return errAnswerGivenUp
		}
		if held == nil {
			held = s.storePermission()
		}
		if held != nil {
			return held
		}
		err := s.answer.Send(bus.SubjectWrite{Subject: queued.ReplySubject, Data: body})
		if err == nil {
			if err := s.answer.Flush(within); err != nil {
				s.logger.Warn("catch-up could not confirm a request's answer reached NATS", "session", queued.SessionID, "context", queued.ContextID, "request_id", queuedID(queued), "error", err)
			}
			return nil
		}
		pause := time.NewTimer(retryPause)
		select {
		case <-pause.C:
		case <-within.Done():
			pause.Stop()
		}
	}
}
