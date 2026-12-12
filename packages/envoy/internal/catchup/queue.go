package catchup

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/nats-io/nats.go/micro"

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
	// pullRetryWait is the wait after a pull of the durable that failed for any reason but the
	// pull's own expiry, so a replica cut off from NATS does not pull in a busy loop.
	pullRetryWait = time.Second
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
	return sid, ctx, found && native.ValidSessionID(sid) && native.ValidContextID(ctx)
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
// could not confirm may still land, run and answer too. A request with no reply subject has no
// one to answer, and is not stored.
func (s *Service) serveCatchup(ctx context.Context, req micro.Request, request listenerwire.CatchupCatchupRequest) (listenerwire.CatchupCatchupAnswer, bool) {
	receivedAt := s.now()
	sid, cid, ok := sessionContext(req.Subject(), listenerwire.CatchupVerbCatchup)
	if !ok {
		return listenerwire.CatchupCatchupAnswer{RequestID: request.RequestID, Refusal: &listenerwire.CatchupRefusal{Code: listenerwire.CatchupRefusalBadRequest}}, true
	}
	if req.Reply() == "" {
		return listenerwire.CatchupCatchupAnswer{}, false
	}
	data, err := listenerwire.EncodeCatchup(listenerwire.CatchupQueuedRequest{
		SessionID:    sid,
		ContextID:    cid,
		Request:      request,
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

// storeRequest stores data on subject of the work queue under the Nats-Msg-Id msgID, and reports
// whether the stream confirmed a fresh store within storeConfirmWait of the call. Each attempt waits
// storeAttemptWait for the stream's acknowledgement, and an attempt that times out or fails before
// the stream answers is sent again under the same id. A refusal of the stream, a duplicate answer
// and the end of the wait each report false at once; so does the end of ctx.
func (s *Service) storeRequest(ctx context.Context, subject, msgID string, data []byte) bool {
	ctx, cancel := context.WithTimeout(ctx, storeConfirmWait)
	defer cancel()
	msg := &nats.Msg{Subject: subject, Header: nats.Header{jetstream.MsgIDHeader: []string{msgID}}, Data: data}
	for {
		attempt, cancelAttempt := context.WithTimeout(ctx, storeAttemptWait)
		ack, err := s.js.PublishMsg(attempt, msg, jetstream.WithExpectStream(topology.CatchupRequestsStream))
		cancelAttempt()
		var refused *jetstream.APIError
		switch {
		case err == nil && ack.Duplicate:
			s.logger.Info("catch-up answered a request unavailable: the queue answered its store as a duplicate", "subject", subject, "msg_id", msgID)
			return false
		case err == nil:
			return true
		case errors.As(err, &refused):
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

// pull takes requests from the queue's durable for as long as ctx lasts: it waits for a free
// reader, then asks the durable for one request, and runs each request it takes on a goroutine of
// its own (run), which frees the reader as it ends. So a replica holds no request it cannot run,
// and while every reader is busy a request waits in the stream for any replica with one free.
func (s *Service) pull(ctx context.Context, durable jetstream.Consumer) {
	defer s.runs.Done()
	for {
		select {
		case s.readers <- struct{}{}:
		case <-ctx.Done():
			return
		}
		msg, err := durable.Next(jetstream.FetchContext(ctx))
		if err != nil {
			<-s.readers
			if ctx.Err() != nil {
				return
			}
			if !errors.Is(err, nats.ErrTimeout) {
				s.logger.Warn("catch-up could not pull the queue's durable", "durable", topology.CatchupRequestsDurable, "error", err)
				wait := time.NewTimer(pullRetryWait)
				select {
				case <-wait.C:
				case <-ctx.Done():
					wait.Stop()
					return
				}
			}
			continue
		}
		s.runs.Add(1)
		go s.run(ctx, msg)
	}
}

// run runs one request the durable delivered, on the reader pull took for it, which it frees as it
// ends. While it lasts it keeps the request in progress (keepInProgress). A request whose receipt
// time is more than Q (Settings.MaxQueueAge) ago on the service's clock is answered unavailable
// with no read; so is a merged-view request, which this build does not read. Every other request
// runs its reads, all within D (Settings.ReadBound) of the run's start (read), and the answer is
// published within the minute after they end or given up (publishAnswer). The request is
// acknowledged once its answer is published or given up, and handed back to the durable at once
// when a stop ends the run before its answer is published, so another replica runs it.
func (s *Service) run(ctx context.Context, msg jetstream.Msg) {
	defer s.runs.Done()
	defer func() { <-s.readers }()
	s.activeReaders.Add(1)
	defer s.activeReaders.Add(-1)
	started := time.Now()
	stopKeeping := s.keepInProgress(msg)
	queued, err := queuedRequest(msg)
	if err != nil {
		stopKeeping()
		s.logger.Error("catch-up dropped a queued request it cannot read", "subject", msg.Subject(), "error", err)
		if err := msg.TermWithReason("not a catch-up queued request"); err != nil {
			s.logger.Warn("catch-up could not drop an unreadable queued request", "subject", msg.Subject(), "error", err)
		}
		return
	}
	var answer listenerwire.CatchupCatchupAnswer
	switch age := s.now().Sub(queued.ReceivedAt); {
	case age > s.settings.MaxQueueAge:
		s.logger.Info("catch-up answered a request unavailable: it waited longer than its queue bound", "session", queued.SessionID, "context", queued.ContextID, "request_id", queued.Request.RequestID, "age", age, "bound", s.settings.MaxQueueAge)
		answer = unavailableAnswer(queued.Request.RequestID)
	case queued.Request.MailboxSeq == nil:
		// The merged view's eligibility rule is not part of this build, so a merged-view read is
		// answered unavailable rather than read without it, and the library asks again.
		answer = unavailableAnswer(queued.Request.RequestID)
	default:
		s.hooks.runStarted(ctx, queued)
		readCtx, cancel := context.WithDeadline(ctx, started.Add(s.settings.ReadBound))
		result, err := s.read(readCtx, queued)
		cancel()
		switch {
		case ctx.Err() != nil:
			stopKeeping()
			s.handBack(msg, queued)
			return
		case err != nil:
			s.logger.Warn("catch-up answered a request unavailable: its read failed", "session", queued.SessionID, "context", queued.ContextID, "request_id", queued.Request.RequestID, "error", err)
			answer = unavailableAnswer(queued.Request.RequestID)
		default:
			answer = listenerwire.CatchupCatchupAnswer{RequestID: queued.Request.RequestID, Result: &result}
		}
	}
	published := s.publishAnswer(ctx, queued, answer)
	if !published && ctx.Err() != nil {
		stopKeeping()
		s.handBack(msg, queued)
		return
	}
	if published {
		s.hooks.answerPublished(ctx, queued)
	}
	stopKeeping()
	ackCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), requestWait)
	defer cancel()
	if err := msg.DoubleAck(ackCtx); err != nil {
		s.logger.Warn("catch-up could not acknowledge a request it answered or gave up", "session", queued.SessionID, "context", queued.ContextID, "request_id", queued.Request.RequestID, "error", err)
	}
}

// queuedRequest is the queued request msg holds, refused unless it decodes as one and names the
// session and context of the queue subject it is stored on.
func queuedRequest(msg jetstream.Msg) (listenerwire.CatchupQueuedRequest, error) {
	queued, err := listenerwire.DecodeCatchup[listenerwire.CatchupQueuedRequest](msg.Data())
	if err != nil {
		return queued, err
	}
	if want := queueSubject(queued.SessionID, queued.ContextID); msg.Subject() != want {
		return queued, fmt.Errorf("a queued request of session %s and context %s is stored on %s, not on its own subject %s", queued.SessionID, queued.ContextID, msg.Subject(), want)
	}
	return queued, nil
}

// keepInProgress sends an in-progress acknowledgement of msg every third of the durable's AckWait,
// read at start, until the function it returns is called, which returns once the sending has
// stopped. The server starts the AckWait clock when it sends the delivery and starts it again at
// each such acknowledgement it processes, so it does not deliver a running request again.
func (s *Service) keepInProgress(msg jetstream.Msg) (stop func()) {
	period := s.ackWait / 3
	if period <= 0 {
		// The server reports the AckWait it applies, so only a durable read that named none
		// comes here.
		period = maxAckWait / 3
	}
	done := make(chan struct{})
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		timer := time.NewTimer(period)
		defer timer.Stop()
		for {
			select {
			case <-timer.C:
				if err := msg.InProgress(); err != nil {
					s.logger.Warn("catch-up could not keep a running request in progress", "subject", msg.Subject(), "error", err)
				}
				timer.Reset(period)
			case <-done:
				return
			}
		}
	}()
	return func() {
		close(done)
		<-stopped
	}
}

// handBack hands msg back to the durable at once, unanswered, so another replica runs it: what a
// stop does with a request whose answer it has not published.
func (s *Service) handBack(msg jetstream.Msg, queued listenerwire.CatchupQueuedRequest) {
	if err := msg.Nak(); err != nil {
		s.logger.Warn("catch-up could not hand a request back at its stop", "session", queued.SessionID, "context", queued.ContextID, "request_id", queued.Request.RequestID, "error", err)
		return
	}
	s.logger.Info("catch-up handed a request back at its stop", "session", queued.SessionID, "context", queued.ContextID, "request_id", queued.Request.RequestID)
}

// publishAnswer publishes answer on the stored reply subject of queued, on the answering
// connection, within answerMinute of the call, which comes as the request's reads end, and reports
// whether it did. Before it, it flushes the storage connection, so every frame the run published
// has reached the server before its answer does. A publish that fails, as one does while the
// connection reconnects, is tried again until the minute ends; at the minute's end, or at ctx's end,
// the answer is given up and nothing more is published for the request, since an answer that late
// can reach the library after it counted the attempt lost.
func (s *Service) publishAnswer(ctx context.Context, queued listenerwire.CatchupQueuedRequest, answer listenerwire.CatchupCatchupAnswer) bool {
	within, cancel := context.WithTimeout(ctx, answerMinute)
	defer cancel()
	body, err := listenerwire.EncodeCatchup(answer)
	if err != nil {
		s.logger.Error("catch-up could not encode a request's answer", "session", queued.SessionID, "context", queued.ContextID, "request_id", queued.Request.RequestID, "error", err)
		return false
	}
	s.hooks.answerDue(within, queued)
	if within.Err() == nil {
		if err := s.store.FlushWithContext(within); err != nil {
			s.logger.Warn("catch-up could not confirm a request's frames before its answer", "session", queued.SessionID, "context", queued.ContextID, "request_id", queued.Request.RequestID, "error", err)
		}
	}
	for {
		if within.Err() != nil {
			if ctx.Err() == nil {
				s.answersGivenUp.Inc()
				s.logger.Warn("catch-up gave up a request's answer at the end of the minute after its reads", "session", queued.SessionID, "context", queued.ContextID, "request_id", queued.Request.RequestID, "bound", answerMinute)
			}
			return false
		}
		err := s.answer.Publish(queued.ReplySubject, body)
		if err == nil {
			if err := s.answer.FlushWithContext(within); err != nil {
				s.logger.Warn("catch-up could not confirm a request's answer reached NATS", "session", queued.SessionID, "context", queued.ContextID, "request_id", queued.Request.RequestID, "error", err)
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
