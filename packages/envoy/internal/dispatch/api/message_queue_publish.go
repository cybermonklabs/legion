package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/deliverymask"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// mayQueueForUnknownSession reports whether an attempt whose last try ended in failure is one
// Dispatch queues itself (queueForUnknownSession): a message to a session, whose attempt names
// that session, whose last try found no live session for it, which this process has a publisher
// for, and which does not ask for a session that is running now.
//
// "no live session" (contracts.NoLiveSession) is the one answer that says neither the listener's
// registry nor its known-session store holds the session: the registry read's 404
// (resolveDeliveryTarget) and the send's own 404 are that fact, so a person sees one outcome for
// it. A session either store holds is the listener's to queue, and it answers the send stopped
// (deliveryOutcome). A send to a stopped Legion agent's session whose read said a Legion daemon
// takes a send to it, and that the listener refused or only stored, is judged by the listener's
// own answer for the route (sendOutcome.refused), "no live session" for that session.
//
// queueForUnknownSession builds the subject from the attempt's session (attemptSessionID), and
// for a record the registry calls gone that is the id the listener answered rather than the one
// the message's target names (resolveDeliveryTarget). So the attempt's session must be the very
// id of the target's parsed session route, and an attempt naming any other session, or none, is
// not queued: a session route's id is never empty (model.ParseRoute), and the subject is always
// that of the session the validated route names, never one an answer put in its place.
//
// A role target keeps its failure: a role whose holder is gone names no session to queue for,
// and a role's message does not belong on the subject of a session that held the role once. A
// send that asks for a running session (connectedOnly, a model or thinking switch) keeps it too,
// since a switch stored for a session that is not running would apply at an unknown later time.
func (s *server) mayQueueForUnknownSession(
	message model.Message, pending pendingMessageDelivery, connectedOnly bool, failure string,
) bool {
	if !s.queuesForUnknownSessions() || connectedOnly || !strings.HasPrefix(failure, contracts.NoLiveSession) {
		return false
	}
	route, err := model.ParseRoute(messageTarget(message.Target))
	return err == nil && route.Kind == "session" && route.ID == pending.resolved.attemptSessionID
}

// queueForUnknownSession queues a targeted message for a session no store of the listener's holds:
// it publishes onto the session's own subject, in the form every reader takes
// (contracts.LegacyAgentSubject, through contracts.AgentSendEnvelope), the envelope the
// listener's send route would have stored for this attempt, under the same dedupe key, and
// answers as a send to a stopped session does - queued, with the envelope it stored, or with
// none and duplicate when the stream already held it.
//
// A message whose issue or source project is closing or private (privateProjectOf, read on the
// system store) is published on that subject's private form instead,
// private.<P>.notifications.agent.<session>, with the envelope's own
// topic left the session's subject, as the listener's send that names the project stores it. Its
// stream id follows the rule of a publish on the envelope's own topic (bus.EnvelopeMsgID of the
// subject it is published on), so a public project's copy goes under the id it went under before
// and a repeat is the duplicate either way.
//
// The listener's delivery of that copy finds no record of the session, waits once for its agent
// wait and then reports the agent wake, which brings a released Legion pod back. For a stopped
// Legion agent whose project answers, an agent whose idle pod the daemon released among them, the
// delivery hands the copy to the agent's daemon after that wait, in place of the wake
// (decideNoRecordAgentMessage and offerAgentDeliveryToLegion in packages/envoy/cmd/listener). The
// session reads the copy from its consumer when it registers again under its id, since that
// consumer starts at the first message stored on the subject that the session has not
// acknowledged. A repeat under the same key - the delivery sweep resuming an attempt whose sender
// died between this publish and its settle, or a Retry in the same mode - is the duplicate the
// stream reports, not a second copy.
//
// A session that does not see the message's issue or source project has nothing queued: the
// attempt settles failed with why (withheldFromMessage), as a send to it does. One whose sight
// Dispatch could not judge has nothing queued on that read either, and its sender queues it
// again on a take-over window of its own (retryQueueForUnknownSession). Both reads come before the
// publish starts (publishQueuedMessage).
//
// A publish error, and a read of the project's state that fails, queue nothing and become a
// failed outcome: the attempt settles failed with failure and the error, so the person can retry
// it. An exit cutoff is returned separately (queuedPublishCutOff): the sweep can resume the same
// attempt under the same key, and a publish that started may still have stored the message.
func (s *server) queueForUnknownSession(
	ctx context.Context, message model.Message, pending pendingMessageDelivery, key string,
	wanted contracts.ExpectsReply, failure string,
) (sendOutcome, error) {
	if pending.limits.Failure != "" {
		return sendOutcome{failure: frameUnreadFailure(pending.resolved.attemptSessionID, errors.New(pending.limits.Failure))}, nil
	}
	if withheld := s.withheldFromMessage(ctx, pending.resolved.attemptSessionID, message, pending); withheld != "" {
		return sendOutcome{failure: withheld}, nil
	}
	// The copy goes to the session's own subject, so its frame is what that session may read
	// (encodeFrame), as a send's is.
	frame, err := s.encodeFrame(ctx, pending.frame, "", pending.resolved.attemptSessionID, pending.limits)
	if err != nil {
		return sendOutcome{failure: frameUnreadFailure(pending.resolved.attemptSessionID, err)}, nil
	}
	envelope := queuedEnvelope(listenerSendInput(
		pending.resolved.attemptSessionID, pending.resolved.Delivery, message.Body, key,
		pending.urgency, wanted, frame, false,
	))
	// The listener refuses to store an envelope that does not validate, and so does this.
	if err := envelope.Validate(); err != nil {
		return sendOutcome{failure: queueFailure(failure, err)}, nil
	}
	private, err := s.privateProjectOf(ctx, pending.project)
	if err != nil {
		return sendOutcome{failure: queueFailure(failure, err)}, nil
	}
	ack, err := s.publishQueuedMessage(ctx, contracts.InProjectForm(private, envelope.Topic), envelope)
	if err != nil {
		if queuedPublishCutOff(err) {
			return sendOutcome{}, err
		}
		return sendOutcome{failure: queueFailure(failure, err)}, nil
	}
	// A duplicate names an envelope JetStream discarded, so the attempt records none, as a send's
	// does.
	if ack.Duplicate {
		return sendOutcome{duplicate: true, queued: true}, nil
	}
	return sendOutcome{envelopeID: &envelope.EventID, queued: true}, nil
}

var (
	errQueuedPublishNotStartedAtExit = errors.New("the exit deadline passed before Dispatch tried to queue the message")
	errQueuedPublishWaitAtExit       = fmt.Errorf("Dispatch stopped waiting for NATS at the exit deadline: %w", bus.ErrUnacknowledged)
)

// queuedPublishCutOff reports whether err is the exit deadline's cutoff of a queued publish
// (publishQueuedMessage), which leaves the attempt pending for the sweep rather than failed.
func queuedPublishCutOff(err error) bool {
	return errors.Is(err, errQueuedPublishNotStartedAtExit) || errors.Is(err, errQueuedPublishWaitAtExit)
}

const queuedPublishExitWarning = "dispatch: stopped waiting for message publish at exit"

// publishQueuedMessage publishes envelope on subject under the stream id of a publish there
// (bus.EnvelopeMsgID), and leaves the delivery's own context with the settlement. At shutdown the
// shared deadline can stop waiting even if the publisher has not returned from NATS. A result
// already available wins, including the publisher's own verdict about whether NATS stored it.
func (s *server) publishQueuedMessage(ctx context.Context, subject string, envelope contracts.Envelope) (contracts.StoredAck, error) {
	exit := s.natsExit.ctx
	publish := s.deps.AgentPublisher.PublishStoredAck
	if exit.Err() != nil {
		return contracts.StoredAck{}, errQueuedPublishNotStartedAtExit
	}
	publishing, cancel := context.WithCancel(ctx)
	var admitted atomic.Bool
	ack, answered, err := bus.Bounded(exit, nil, func() (contracts.StoredAck, error) {
		if exit.Err() != nil || !admitted.CompareAndSwap(false, true) || exit.Err() != nil {
			return contracts.StoredAck{}, errQueuedPublishNotStartedAtExit
		}
		return publish(publishing, subject, envelope, bus.EnvelopeMsgID(envelope, subject))
	})
	cancel()
	if answered {
		return ack, err
	}
	// If the worker did not acquire permission, claim it now so it cannot start.
	if admitted.CompareAndSwap(false, true) {
		return contracts.StoredAck{}, errQueuedPublishNotStartedAtExit
	}
	slog.Warn(queuedPublishExitWarning, "topic", envelope.Topic, "event_id", envelope.EventID, "error", errQueuedPublishWaitAtExit)
	return contracts.StoredAck{}, errQueuedPublishWaitAtExit
}

// retryQueueForUnknownSession is a sender's queue of its message for a session no store of the
// listener's holds (deliverMessageWith, where mayQueueForUnknownSession answers so for last, the
// last try's outcome): it answers the attempt as the claim was last renewed and the outcome the
// sender settles with, last itself where nothing was queued.
//
// The last try was a listener call with nothing held, and a delete that committed during it
// settled the attempt and moved its claim (queueDeletedPostSettlement); a copy published now would
// store the deleted body for the session to read when it registers again. So the claim is
// re-checked first, in a statement scoped to it, as every try's renew is (renewStep,
// holdMessageDeliveryClaim), and a claim no longer this sender's publishes nothing: the settle
// reads the row as it stands and appends whatever receipt that row still owes.
//
// A queue whose session's sight could not be judged publishes nothing and is tried again,
// renewing the claim first as every try does. A queue that published, one that was withheld, and
// one whose publish failed (queueFailure, which keeps the last try's "no live session" in front)
// end the tries and settle as they stand. A publish the exit deadline cut off ends them too, and
// its cutoff is the error answered (queuedPublishCutOff), with the outcome of no try.
func (s *server) retryQueueForUnknownSession(
	ctx context.Context, message model.Message, pending pendingMessageDelivery, key string,
	wanted contracts.ExpectsReply, last sendOutcome,
) (pendingMessageDelivery, sendOutcome, error) {
	held := true
	renew := renewStep(&pending, &held, func(current pendingMessageDelivery) (pendingMessageDelivery, bool, error) {
		return s.holdMessageDeliveryClaim(ctx, message, current, current)
	})
	if _, err := renew(); err != nil || !held {
		return pending, last, err
	}
	outcome := last
	var cutoff error
	queue := s.newTakeoverRetry()
	err := queue.retry(ctx,
		func() string {
			outcome, cutoff = s.queueForUnknownSession(ctx, message, pending, key, wanted, last.failure)
			if cutoff != nil || strings.HasPrefix(outcome.failure, deliverymask.NoLiveSessionPrefix) {
				return ""
			}
			return outcome.failure
		},
		renew,
	)
	if err == nil {
		err = cutoff
	}
	return pending, outcome, err
}

// queueFailure keeps the listener's "no live session <id>" and says why Dispatch could not
// confirm the queued copy.
func queueFailure(failure string, err error) string {
	return failure + "; Dispatch could not queue it for the session: " + err.Error()
}

// queuedEnvelope is the envelope the listener's send route stores for input: built with the
// builder that route uses (contracts.AgentSendEnvelope), on the session's own subject under
// AgentSendDedupeKey(session, idempotency key), from the message Client.Send writes its body from
// (dispatchenvoy.SendInput.EnvelopeMessage). A send that did reach the listener and the copy
// Dispatch queued are then one message under one stream id (bus.ForwardMsgID), which the stream
// stores once.
func queuedEnvelope(input dispatchenvoy.SendInput) contracts.Envelope {
	return contracts.AgentSendEnvelope(input.TargetSession, input.IdempotencyKey, input.EnvelopeMessage())
}

// AgentPublishRecorder is the AgentPublisher of a test process that has no NATS: the browser
// suite runs Dispatch with DISPATCH_NATS_DISABLED=1 and its test hooks on, and reads what this
// process queued through GET /api/v1/messages/_test/queued. It stores an envelope once per subject
// and dedupe key and reports a repeat as a duplicate, as the stream does for an envelope it
// already holds. It records in this process's memory alone, so a test reads it from the process
// that queued the message.
type AgentPublishRecorder struct {
	mu     sync.Mutex
	copies []queuedCopy
}

// queuedCopy is one envelope a recorder holds and the subject it was published on, which is the
// private form of the envelope's own topic for a message of a closing or private project.
type queuedCopy struct {
	subject  string
	envelope contracts.Envelope
}

// NewAgentPublishRecorder returns a recorder that holds nothing yet.
func NewAgentPublishRecorder() *AgentPublishRecorder {
	return &AgentPublishRecorder{}
}

// PublishStoredAck records envelope on subject, or reports it a duplicate of one recorded on the
// same subject under the same dedupe key. A ctx that has ended records nothing, as a publish
// whose ctx has ended sends nothing. The message id is the stream's to read, and the recorder
// reads none.
func (r *AgentPublishRecorder) PublishStoredAck(ctx context.Context, subject string, envelope contracts.Envelope, _ string) (contracts.StoredAck, error) {
	if err := ctx.Err(); err != nil {
		return contracts.StoredAck{}, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, stored := range r.copies {
		if stored.subject == subject && stored.envelope.DedupeKey == envelope.DedupeKey {
			return contracts.StoredAck{Duplicate: true}, nil
		}
	}
	r.copies = append(r.copies, queuedCopy{subject: subject, envelope: envelope})
	return contracts.StoredAck{}, nil
}

// recorded answers every copy recorded so far with the subject it was published on, oldest first.
func (r *AgentPublishRecorder) recorded() []queuedCopy {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.copies)
}

// queuedMessages is the body GET /api/v1/messages/_test/queued and GET
// /api/v2/_test/messages/queued answer.
type queuedMessages struct {
	Queued []queuedMessage `json:"queued"`
}

// queuedMessage is one envelope this process queued, as the stream would hold it: the subject it
// is stored on and the fields a test compares with the message it sent.
type queuedMessage struct {
	Subject        string `json:"subject"`
	DedupeKey      string `json:"dedupe_key"`
	EventID        string `json:"event_id"`
	Source         string `json:"source"`
	PayloadSummary string `json:"payload_summary"`
	// Payload is the delivery frame the listener's send would have carried, as its JSON text.
	Payload string `json:"payload"`
	Urgency string `json:"urgency,omitempty"`
}

// listQueuedMessages answers {"queued": [...]}: every targeted message this process queued
// itself for a session no store of the listener's held, oldest first. It answers 404
// QUEUED_ON_BUS on a process that publishes them to the bus, where the stream is what holds them.
func (s *server) listQueuedMessages(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	recorder, ok := s.deps.AgentPublisher.(*AgentPublishRecorder)
	if !ok {
		writeError(w, r, apicode.QueuedOnBus,
			"this process queues targeted messages on the bus, not in a test hook's recorder")
		return
	}
	stored := recorder.recorded()
	queued := make([]queuedMessage, len(stored))
	for index, copied := range stored {
		envelope := copied.envelope
		queued[index] = queuedMessage{
			Subject:        copied.subject,
			DedupeKey:      envelope.DedupeKey,
			EventID:        envelope.EventID,
			Source:         envelope.Source,
			PayloadSummary: envelope.PayloadSummary,
			Payload:        envelope.Payload,
			Urgency:        envelope.Urgency,
		}
	}
	WriteJSON(w, http.StatusOK, queuedMessages{Queued: queued})
}
