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

var errStoredCopyUnread = errors.New("no stored copy read")

type storedPublish func(ctx context.Context, item contracts.Envelope) (bus.StoredAck, error)

type storedReader interface {
	NextStoredMessage(ctx context.Context, subject string, seq uint64) (bus.StoredMessage, error)
}

type requestSender struct {
	eventID, source, session string
	proven                   bool
	tokenSession             string
	readsKeyTaken            bool
}

func senderOf(r *http.Request, item contracts.Envelope) requestSender {
	sender := requestSender{eventID: item.EventID, source: item.Source, session: item.SourceSession, readsKeyTaken: readsKeyTaken(r)}
	if caller, ok := brokerCaller(r); ok {
		sender.proven, sender.tokenSession = true, caller.Session
	}
	return sender
}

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

func (s requestSender) mayRead(held contracts.Envelope) bool {
	if held.EventID == s.eventID {
		return true
	}
	return held.SourceSession != "" && held.Source == s.source && held.SourceSession == s.session &&
		(!s.proven || held.SourceSession == s.tokenSession)
}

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

func (rec *requestRecord) answerStored(item *contracts.Envelope, held contracts.Envelope, sender requestSender) (duplicate bool) {
	duplicate = held.EventID != item.EventID
	rec.source, rec.sourceSession = item.Source, item.SourceSession
	rec.held = held.EventID
	rec.item = nil
	*item = sender.answer(held, *item)
	return duplicate
}

type mayBeOwnUnread struct{ error }

func (e mayBeOwnUnread) Unwrap() []error { return []error{e.error, bus.ErrUnacknowledged} }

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
