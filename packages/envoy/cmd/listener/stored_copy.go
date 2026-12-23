package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
)

// errStoredCopyUnread is wrapped by the error of a send, a topic publish or a role forward whose
// message id the stream already knows when the listener read no stored copy to answer: the copy a
// duplicate verdict named could not be read (storedCopy). A publish or a role forward the stream
// refuses while an earlier one under the same message id is still in process
// (bus.ErrDuplicateInProcess) is no such error: it is made again until the stream names the
// earlier one's copy (publishPastInProcess, which publishHeld and startRoleForward take), and a
// request that ends first is the 503 under earlierAttemptInProcessPrefix. The read's cause stays
// wrapped so a caller holding a lock can release it and retry after a connection loss.
// writeBusUnavailable answers it 503 with Retry-After: 1 under storedCopyUnreadablePrefix,
// whatever the read met. A copy that may be the request's own also
// wraps bus.ErrUnacknowledged (mayBeOwnUnread), which the 503 then says with
// listenerwire.CodeMaybeStored (mayHaveStored). Every error wrapping errStoredCopyUnread is written
// "<its text>: <reason>", so writeBusUnavailable writes the reason alone after the prefix.
var errStoredCopyUnread = errors.New("no stored copy read")

// storedPublish is the publish of an envelope on its own topic that returns the stream's
// acknowledgement: for the send route bus.Client.PublishAckWithinKeptFor, or
// PublishAckByKeyWithinKeptFor for a send that names its idempotency_key; for the publish route
// bus.Client.PublishAckOn bound to the transport that route decided, or PublishAckByKeyOn for a
// publish that names its idempotency_key; and a function of the test's own where a
// test stands in for an answer of the stream's, as keptRolePublish is for a keep.
type storedPublish func(ctx context.Context, item contracts.Envelope) (bus.StoredAck, error)

// storedReader reads the message the stream holds on a subject at a sequence or after it:
// bus.Client in the listener, and a reader of the test's own where a test stands in for a read
// that does not answer.
type storedReader interface {
	NextStoredMessage(ctx context.Context, subject string, seq uint64) (bus.StoredMessage, error)
}

// requestSender is who a send or a publish speaks for, which decides how much of a stored copy
// its answer may carry (answer): the event_id, source and source_session of the envelope the
// route built from the request, where the request presented a secrets-broker token the session
// that token proves (brokerCaller), and whether the request names the key-taken answer as one it
// reads (listenerwire.ReadsKeyTaken).
type requestSender struct {
	eventID, source, session string
	proven                   bool
	tokenSession             string
	readsKeyTaken            bool
}

// senderOf is the sender of r, whose route built item from it.
func senderOf(r *http.Request, item contracts.Envelope) requestSender {
	sender := requestSender{eventID: item.EventID, source: item.Source, session: item.SourceSession, readsKeyTaken: readsKeyTaken(r)}
	if caller, ok := brokerCaller(r); ok {
		sender.proven, sender.tokenSession = true, caller.Session
	}
	return sender
}

// readsKeyTaken is whether r names the key-taken answer among those it reads, in any of its
// listenerwire.ReadsHeader values, with any case and spacing.
func readsKeyTaken(r *http.Request) bool {
	for _, value := range r.Header.Values(listenerwire.ReadsHeader) {
		for _, token := range strings.Split(value, ",") {
			if strings.EqualFold(strings.TrimSpace(token), listenerwire.ReadsKeyTaken) {
				return true
			}
		}
	}
	return false
}

// answer is held, a copy the stream holds under a request's message id, as the request's answer
// may carry it; asked is the envelope the route built for the request. A copy the sender may read
// (mayRead) is answered whole. Any other copy is another sender's message under a key this caller
// repeated, which may be known or guessed (a Dispatch mention key, a role key taken verbatim, the
// Legion daemon's sequential legion-outbox keys), so the answer gives none of what the other
// sender wrote or who it is (payload, payload_summary, payload_ref, source, source_event_id,
// source_session, sender, trace_id and the rest). To a request that reads the key-taken answer
// (listenerwire.ReadsKeyTaken) it says only that the key is taken: the copy's event_id and its
// times, with the topic and dedupe key it was stored under and the reply it asks for
// (expects_reply, which every answer of a stored copy names, expectsReplyAnswer). To any other
// request it is asked, the answer a listener before the key-taken answer gave every repeat, which
// a client that parses every answer as a whole envelope reads, and which the route marks as a
// duplicate (answerStored).
func (s requestSender) answer(held, asked contracts.Envelope) contracts.Envelope {
	switch {
	case s.mayRead(held):
		return held
	case s.readsKeyTaken:
		return contracts.Envelope{
			EventID:      held.EventID,
			Topic:        held.Topic,
			DedupeKey:    held.DedupeKey,
			IssuedAt:     held.IssuedAt,
			ExpiresAt:    held.ExpiresAt,
			KeptAt:       held.KeptAt,
			ExpectsReply: held.ExpectsReply,
		}
	default:
		return asked
	}
}

// mayRead is whether the sender may read held whole: held is the request's own copy (its own
// event_id, which the bus's resend or a role send's own earlier forward or keep stored), or held
// names a session and its source and source_session are the request's, where, when the request
// proved a session with a broker token, that is held's. A copy that names no session has no owner
// a caller can prove, so it is whole only for its own request: a caller that names no session,
// with or without a token, may be anyone that names none, the Legion daemon's role messages
// (no source and no session) and Dispatch's sends among them.
func (s requestSender) mayRead(held contracts.Envelope) bool {
	if held.EventID == s.eventID {
		return true
	}
	return held.SourceSession != "" && held.Source == s.source && held.SourceSession == s.session &&
		(!s.proven || held.SourceSession == s.tokenSession)
}

// publishHeld publishes *item within ctx through publish, marks record's charge by the stream's
// answer to that publish (senderCharge.published), and leaves in *item the answer of the envelope
// the stream holds for it, which it reads through reader, as sender may read it
// (requestRecord.answerStored). It is the one publish of the topic publish and of a send that
// names no idempotency_key (a keyed send's is publishSend), so neither answers its own envelope
// for a copy its sender may read, or names another sender's words: a route answers *item. It
// publishes through publishPastInProcess, so a refusal of the publish as still in process under an
// earlier one is made again until the stream names that one's copy. The pause before each such
// send is waited on the real clock (clock.Real), on which the route's own window already runs.
//
// A publish the stream stored as a new copy leaves *item as it was, and duplicate false. A
// duplicate verdict names the copy the stream holds under the same message id, at its sequence
// (bus.StoredAck), and *item becomes the answer of that copy as storedCopy reads it: whole for its
// own sender, and for anyone else the key-taken answer or the envelope the route built
// (requestSender.answer). duplicate is whether that copy is another request's, which is when its
// event_id is not *item's: a caller's repeat under the same idempotency_key built a new envelope,
// with a new event_id, that no stored message carries. A verdict that answers the bus's own resend
// after a lost connection (bus.StoredAck.Resent) can name the copy this request's first send
// stored, which carries its own event_id: that copy is this request's, answered with no duplicate
// as any new copy is.
//
// A copy that cannot be read is an error wrapping errStoredCopyUnread, with *item untouched, and
// the charge stays marked by the publish's own answer. A copy that cannot be read after the
// publish was sent again (bus.StoredAck.Resent: the bus's resend, or publishPastInProcess's after
// an in-process refusal of a send nothing answered) may be the one this request's first send
// stored, so that error is bus.ErrUnacknowledged too (mayBeOwnUnread), and its 503 says
// maybe_stored as every answer that may have stored the message does (mayHaveStored).
func publishHeld(ctx context.Context, reader storedReader, publish storedPublish, record *requestRecord, sender requestSender, item *contracts.Envelope) (duplicate bool, err error) {
	ack, err := publishAndCharge(ctx, publish, record, *item)
	if err != nil || !ack.Duplicate {
		return false, err
	}
	held, _, err := storedCopy(ctx, reader, item.Topic, *item, ack.Sequence)
	if err != nil {
		if ack.Resent {
			return false, mayBeOwnUnread{err}
		}
		return false, err
	}
	return record.answerStored(item, held, sender), nil
}

func publishAndCharge(ctx context.Context, publish storedPublish, record *requestRecord, item contracts.Envelope) (bus.StoredAck, error) {
	ack, err := publishPastInProcess(ctx, clock.Real(), func() (bus.StoredAck, error) { return publish(ctx, item) })
	record.charge.published(ack, err)
	return ack, err
}

// publishSend is the send route's publish: publishHeld for a send that names no idempotency_key.
// A keyed send's id is shared with its hand-off, so its duplicate verdict is read through
// readKeyedCopy, which answers either destination; a hand-off it names is returned for the route
// to answer as one, and nothing is chosen again.
func publishSend(ctx context.Context, reader storedReader, publish storedPublish, record *requestRecord, sender requestSender, item *contracts.Envelope, keyed bool) (handed *legionHandedOff, duplicate bool, err error) {
	if !keyed {
		duplicate, err = publishHeld(ctx, reader, publish, record, sender, item)
		return nil, duplicate, err
	}
	ack, err := publishAndCharge(ctx, publish, record, *item)
	if err != nil || !ack.Duplicate {
		return nil, false, err
	}
	repeat, err := readKeyedCopy(ctx, reader, *item, ack.Sequence)
	if err != nil {
		if ack.Resent {
			err = mayBeOwnUnread{err}
		}
		return nil, false, err
	}
	return repeat.handoff, record.answerStored(item, repeat.held, sender), nil
}

// answerStored makes *item, the envelope a route built for its request, the answer of held, a
// copy the stream or the role's kept lane holds under the request's message id, as sender may
// read it (requestSender.answer). The record's line then names that copy's event_id, whatever the
// answer carries, and the requesting envelope's source and source_session. duplicate reports
// whether the held copy has a different event_id from the requesting envelope.
func (rec *requestRecord) answerStored(item *contracts.Envelope, held contracts.Envelope, sender requestSender) (duplicate bool) {
	duplicate = held.EventID != item.EventID
	rec.source, rec.sourceSession = item.Source, item.SourceSession
	rec.held = held.EventID
	rec.item = nil
	*item = sender.answer(held, *item)
	return duplicate
}

// mayBeOwnUnread is a stored copy that could not be read when it may be the request's own: after a
// resend's duplicate verdict (publishHeld), and after a role forward of the same send that failed
// with no refusal (roleSend.heldCopy). It is the read's own error, whose text it keeps, and
// bus.ErrUnacknowledged, since an earlier send went unanswered and may have stored the copy the
// verdict names.
type mayBeOwnUnread struct{ error }

func (e mayBeOwnUnread) Unwrap() []error { return []error{e.error, bus.ErrUnacknowledged} }

// storedCopy reads, through reader, the copy a duplicate verdict on item's publish to subject
// named at seq: the message the stream holds at seq on subject, item's own topic for a send or a
// topic publish and the holder's agent subject for a role forward (roleSend.heldCopy). Its
// message id is made of its dedupe key (with a hash of a Legion daemon outbox key's content,
// bus.MsgIDKey) and the subject it was stored on (bus.ForwardMsgID, or the
// id a role forward takes past a withdrawn frame, withdrawnForwardMsgID), save a keyed send's
// hand-off, which is stored on the session's hand-off subject under the id its agent subject's
// copy takes (legionHandoffTarget.msgID). The read is of subject alone, so the message is that
// copy only when it is at seq itself and carries item's dedupe key. Its envelope's own topic is
// not compared: a role forward stored on a holder's agent subject under that holder's own send key
// (contracts.RoleForwardDedupeKey) keeps its role topic, and is the copy a direct send under the
// same key repeats. The second result is the stored message, including its time and any keep
// headers. Every other answer is an error wrapping errStoredCopyUnread:
//
//   - sequence 0, which names no copy, refused before any read as a defence: the read would hand
//     back the subject's first message, another one. nats-server v2.10.29 acknowledged a
//     duplicate at 0 for an id it had staged there (server/jetstream_cluster.go:7984-7996); the
//     2.11 line answers a staged id with the in-process error 10158 instead (:8571-8579 in
//     v2.11.12-RC.1), and v2.12.0 and later stage nothing, so no server the listener admits
//     sends one;
//   - a read that failed or did not answer within ctx;
//   - a stream that holds nothing at seq on subject (a notAtSequence), as after an operator's
//     delete, or at the edge of the 72-hour age, which equals the duplicate window, where the
//     stream can still remember an id whose copy has aged out: the next message on subject, or
//     none, is no copy of this message, whatever dedupe key it carries;
//   - a message there that does not decode, or carries another dedupe key.
func storedCopy(ctx context.Context, reader storedReader, subject string, item contracts.Envelope, seq uint64) (contracts.Envelope, bus.StoredMessage, error) {
	stored, err := readStoredAt(ctx, reader, subject, seq)
	if err != nil {
		return contracts.Envelope{}, bus.StoredMessage{}, fmt.Errorf("%w: %w", errStoredCopyUnread, err)
	}
	var held contracts.Envelope
	if err := json.Unmarshal(stored.Data, &held); err != nil {
		return contracts.Envelope{}, bus.StoredMessage{}, fmt.Errorf("%w: decode sequence %d of %s: %v", errStoredCopyUnread, seq, subject, err)
	}
	if held.DedupeKey != item.DedupeKey {
		return contracts.Envelope{}, bus.StoredMessage{}, fmt.Errorf("%w: sequence %d of %s holds dedupe key %q, not %q",
			errStoredCopyUnread, seq, subject, held.DedupeKey, item.DedupeKey)
	}
	return held, stored, nil
}

func readStoredAt(ctx context.Context, reader storedReader, subject string, seq uint64) (bus.StoredMessage, error) {
	if seq == 0 {
		return bus.StoredMessage{}, fmt.Errorf("the stream's duplicate verdict on %s named no sequence", subject)
	}
	stored, err := reader.NextStoredMessage(ctx, subject, seq)
	if errors.Is(err, nats.ErrMsgNotFound) {
		return bus.StoredMessage{}, &notAtSequence{seq: seq, err: fmt.Errorf("read sequence %d of %s: %w", seq, subject, err)}
	}
	if err != nil {
		return bus.StoredMessage{}, fmt.Errorf("read sequence %d of %s: %w", seq, subject, err)
	}
	if stored.Sequence != seq {
		return bus.StoredMessage{}, &notAtSequence{seq: seq, err: fmt.Errorf("the stream holds nothing at sequence %d of %s, and its next message there is at %d", seq, subject, stored.Sequence)}
	}
	return stored, nil
}

// notAtSequence is a read of a duplicate verdict's sequence on a subject that holds nothing at it.
type notAtSequence struct {
	seq uint64
	err error
}

func (e *notAtSequence) Error() string { return e.err.Error() }

func (e *notAtSequence) Unwrap() error { return e.err }

// keyedSendMsgID is the one message id of a send that names its idempotency_key, whichever
// destination takes it: its copy on the target's agent subject (bus.PublishAckByKeyWithinKeptFor)
// and a hand-off to a Legion daemon, from the session route (sendHandler) or the role route
// (handOffOrKeepRoleSend), whatever the role's claim names by then. It is made of the send's
// dedupe key, which names the target session and the key (contracts.AgentSendDedupeKey), and of
// the target's agent subject, both as the sender addressed them, never the session a role resolves
// to, so every retry under the key takes the same id. A send that names no idempotencyKey has
// none: empty.
func keyedSendMsgID(item contracts.Envelope, idempotencyKey string) string {
	if idempotencyKey == "" {
		return ""
	}
	return bus.ForwardMsgID(item.DedupeKey, item.Topic)
}

// keyedRepeat is what an earlier send under the same idempotency_key stored, as read back
// (readKeyedCopy): its copy on the target's agent subject, or, with handoff set, its hand-off.
// unread is set instead where the stream holds the id but its message could not be read: the
// route still raises a stopped session's wake, which needs no read of the copy, before it answers
// that error.
type keyedRepeat struct {
	held    contracts.Envelope
	handoff *legionHandedOff
	unread  error
}

// errKeyedLookupFailed wraps a failed lookup of a keyed send's id (bus.Client.StoredUnderID), which
// published nothing of the message, so writeBusUnavailable answers it the not-sent 503.
var errKeyedLookupFailed = errors.New("the keyed send lookup failed")

func readKeyedCopy(ctx context.Context, reader storedReader, item contracts.Envelope, seq uint64) (*keyedRepeat, error) {
	stored, err := readStoredAt(ctx, reader, ">", seq)
	if err == nil && stored.Subject != item.Topic && !isLegionHandoffSubject(stored.Subject) {
		err = fmt.Errorf("sequence %d holds a message on %s, which is neither %s nor a hand-off subject", seq, stored.Subject, item.Topic)
	}
	var handoff listenerwire.LegionHandoff
	held := &handoff.Envelope
	if err == nil && stored.Subject == item.Topic {
		held = &contracts.Envelope{}
		err = json.Unmarshal(stored.Data, held)
	} else if err == nil {
		err = json.Unmarshal(stored.Data, &handoff)
	}
	if err == nil && held.DedupeKey != item.DedupeKey {
		err = fmt.Errorf("sequence %d of %s holds dedupe key %q, not %q", seq, stored.Subject, held.DedupeKey, item.DedupeKey)
	}
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errStoredCopyUnread, err)
	}
	repeat := &keyedRepeat{held: *held}
	if stored.Subject != item.Topic {
		repeat.handoff = &legionHandedOff{LegionHandoff: handoff, subject: stored.Subject, ack: bus.StoredAck{Sequence: seq, Duplicate: true}}
	}
	return repeat, nil
}

// lookUpKeyedRepeat asks the stream, before anything is probed or decided, whether keyed, the
// message id of a send that names its idempotency_key (keyedSendMsgID), already stored a message
// (bus.Client.StoredUnderID), and reads that message back at its sequence on whatever subject holds
// it, so a retry keeps the destination its first send took, its copy for the session or its
// hand-off, and the stream never holds both. A copy a role's kept lane holds is stored under its
// own id (bus.KeptMsgID) and is no destination this looks up. The route calls it once
// the sender and the private rule are checked, never before. It answers, and reports answered,
// two ways: a hand-off to a Legion daemon on its hand-off subject
// (notifications.legion.<project>.agents.<session>), from either route, is the 200 of that
// hand-off (handedOffSendResponse); a lookup that did not answer is the not-sent 503, since no
// message was published (errKeyedLookupFailed). A copy on the agent subject is returned for the
// route to answer once it has read the session's state, deciding nothing again but a stopped
// session's wake, which it raises again under the key the stream stores once; so is a message the
// id names that cannot be read as a copy of this send on the target's agent subject or as its
// hand-off (keyedRepeat.unread), which the route then answers the retryable 503 under
// storedCopyUnreadablePrefix. A copy is answered as sender may read it
// (requestRecord.answerStored, after readKeyedCopy's dedupe-key check), and none of these costs
// anything (senderCharge.forgive).
//
// A refused stream publish still reaches core subscribers of its subject, so the lookup carries an
// empty body on the exception lane of the target's agent subject (bus.ExceptionTopicPrefix) rather
// than on the agent subject itself: a host reading the session's messages over core NATS never sees
// it. The stream keeps one record of ids for all its subjects, every listener's grant may publish
// that lane (natsgrant.Listener, Edge and Dispatch), and Envoy reads it only from the stream, which
// stores nothing of a lookup. An empty keyed, a send with no key, looks nothing up. A send whose
// lane a narrowing took from the deployed stream, as a fresh read of its subjects confirms
// (bus.Client.UndeployedRefusal), skips the lookup and logs a WARN once per lane: no stream answers
// a lookup there, and a hand-off's own publish under keyed then tells a repeat by its duplicate
// verdict.
func lookUpKeyedRepeat(ctx context.Context, r *http.Request, w http.ResponseWriter, d *listenerDeps, record *requestRecord, item *contracts.Envelope, sender requestSender, expectsReply json.RawMessage, keyed string) (repeat *keyedRepeat, answered bool) {
	if keyed == "" {
		return nil, false
	}
	lane := bus.ExceptionTopicPrefix + item.Topic
	if d.client.UndeployedRefusal(ctx, lane) != nil {
		if d.lookupLaneWarnings.first(lane) {
			record.logger.Warn("listener skipped a keyed send lookup because the deployed stream does not capture its lane",
				slog.String("lane", lane))
		}
		return nil, false
	}
	seq, found, err := d.client.StoredUnderID(ctx, lane, keyed)
	if err != nil {
		record.refuseBusUnavailable(w, fmt.Errorf("%w: %w", errKeyedLookupFailed, err))
		return nil, true
	}
	if !found {
		return nil, false
	}
	repeat, err = readKeyedCopy(ctx, d.client, *item, seq)
	record.charge.forgive()
	if err != nil {
		return &keyedRepeat{unread: err}, false
	}
	if repeat.handoff == nil {
		return repeat, false
	}
	duplicate := record.answerStored(item, repeat.held, sender)
	record.accept(w, handedOffSendResponse(ctx, r, d, *item, expectsReply, repeat.handoff, duplicate))
	return nil, true
}

// lookupLaneWarnings is the set of lookup lanes a narrowing took from the deployed stream that
// lookUpKeyedRepeat has warned of, so it warns once per lane rather than on every keyed send. The
// deps hold it by pointer: tests copy listenerDeps by value, and a sync.Map must not be copied.
type lookupLaneWarnings struct{ lanes sync.Map }

// first records lane and reports whether it was not yet recorded. A nil set records nothing and
// finds every lane new.
func (w *lookupLaneWarnings) first(lane string) bool {
	if w == nil {
		return true
	}
	_, recorded := w.lanes.LoadOrStore(lane, struct{}{})
	return !recorded
}
