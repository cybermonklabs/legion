package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/roleframe"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

var errStoredCopyUnread = errors.New("no stored copy read")

type storedPublish func(ctx context.Context, item contracts.Envelope) (bus.StoredAck, error)

type storedReader interface {
	NextStoredMessage(ctx context.Context, subject string, seq uint64) (bus.StoredMessage, error)
}

type copyReader interface {
	storedReader
	StoredCopyAt(ctx context.Context, seq uint64, subjects ...string) (bus.StoredMessage, error)
}

type requestSender struct {
	eventID, source, session string
	proven                   bool
	tokenSession             string
	readsKeyTaken            bool
	authorization            *mailAuthorization
}

func senderOf(r *http.Request, item contracts.Envelope) requestSender {
	sender := requestSender{eventID: item.EventID, source: item.Source, session: item.SourceSession, readsKeyTaken: readsKeyTaken(r)}
	sender.authorization = mailAuthorizationOf(r.Context())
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
	own := s.sent(held)
	switch {
	case held.EventID == s.eventID, own && s.authorization.names(held.SourceSession) && s.authorization.reads(held.Topic):
		return s.authorization.envelope(held)
	case own && sameMessage(held, asked):
		return s.authorization.envelope(storedAs(asked, held))
	case s.readsKeyTaken:
		return storedAs(contracts.Envelope{Topic: asked.Topic, DedupeKey: held.DedupeKey}, held)
	}
	return s.authorization.envelope(asked)
}

func storedAs(item, held contracts.Envelope) contracts.Envelope {
	item.EventID, item.IssuedAt, item.ExpiresAt, item.KeptAt, item.ExpectsReply = held.EventID, held.IssuedAt, held.ExpiresAt, held.KeptAt, held.ExpectsReply
	return item
}

func (s requestSender) sent(held contracts.Envelope) bool {
	return held.SourceSession != "" && held.Source == s.source && held.SourceSession == s.session &&
		(!s.proven || held.SourceSession == s.tokenSession)
}

func sameMessage(held, asked contracts.Envelope) bool {
	return sameTopic(held.Topic, asked.Topic) && held.PayloadSummary == asked.PayloadSummary && held.Payload == asked.Payload
}

func sameTopic(held, asked string) bool {
	if held == asked {
		return true
	}
	role, isRole := roleframe.RoleOfTopic(held)
	other, _ := roleframe.RoleOfTopic(asked)
	return isRole && role == other
}

func publishHeld(ctx context.Context, reader copyReader, subject string, publish storedPublish, record *requestRecord, sender requestSender, item *contracts.Envelope) (duplicate bool, err error) {
	ack, err := publishAndCharge(ctx, publish, record, *item)
	if err != nil || !ack.Duplicate {
		return false, err
	}
	held, _, err := storedCopy(ctx, reader, subject, *item, ack.Sequence)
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

func publishSend(ctx context.Context, reader copyReader, subject string, publish storedPublish, record *requestRecord, sender requestSender, item *contracts.Envelope, keyed bool) (handed *legionHandedOff, duplicate bool, err error) {
	if !keyed {
		duplicate, err = publishHeld(ctx, reader, subject, publish, record, sender, item)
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

func storedCopy(ctx context.Context, reader copyReader, subject string, item contracts.Envelope, seq uint64) (contracts.Envelope, bus.StoredMessage, error) {
	stored, err := readCopyAt(ctx, reader, subject, seq)
	if err != nil {
		return contracts.Envelope{}, bus.StoredMessage{}, fmt.Errorf("%w: %w", errStoredCopyUnread, err)
	}
	var held contracts.Envelope
	if err := json.Unmarshal(stored.Data, &held); err != nil {
		return contracts.Envelope{}, bus.StoredMessage{}, fmt.Errorf("%w: decode sequence %d of %s: %v", errStoredCopyUnread, seq, subject, contracts.DecodeFault(err))
	}
	if held.DedupeKey != item.DedupeKey {
		return contracts.Envelope{}, bus.StoredMessage{}, fmt.Errorf("%w: sequence %d of %s holds dedupe key %q, not %q",
			errStoredCopyUnread, seq, subject, held.DedupeKey, item.DedupeKey)
	}
	return held, stored, nil
}

func readCopyAt(ctx context.Context, reader copyReader, subject string, seq uint64) (bus.StoredMessage, error) {
	agent, session := subject, sessionNamedBy(subject)
	onForm := contracts.DispatchFormFor(subject, session)
	if seq == 0 || !onForm && !strings.HasPrefix(subject, contracts.AgentTopicPrefix) {
		return readStoredAt(ctx, reader, subject, seq)
	}
	if onForm {
		agent = contracts.LegacyAgentSubject(session)
	}
	stored, err := reader.StoredCopyAt(bus.WithStoredReadOwner(ctx, bus.AgentReadOwner, session), seq,
		agent, native.DispatchAgentPrefix+"*."+session)
	if err != nil {
		if errors.Is(err, bus.ErrUnreadableSubject) {
			return bus.StoredMessage{}, fmt.Errorf("read sequence %d of %s: %w", seq, subject, bus.ErrUnreadableSubject)
		}
		return bus.StoredMessage{}, fmt.Errorf("read sequence %d of %s: %w", seq, subject, err)
	}
	if stored.Subject != agent && !contracts.DispatchFormFor(stored.Subject, session) {
		return bus.StoredMessage{}, fmt.Errorf("the stream holds no copy for %s at sequence %d", subject, seq)
	}
	return stored, nil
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

func storedMessageOn(ctx context.Context, reader storedReader, subject string, seq uint64) (bus.StoredMessage, error) {
	stored, err := readStoredAt(ctx, reader, subject, seq)
	if err == nil && stored.Subject != subject {
		err = fmt.Errorf("the stream holds sequence %d on %s, not %s", seq, stored.Subject, subject)
	}
	return stored, err
}

type notAtSequence struct {
	seq uint64
	err error
}

func (e *notAtSequence) Error() string { return e.err.Error() }

func (e *notAtSequence) Unwrap() error { return e.err }

type keyedRepeat struct {
	held    contracts.Envelope
	handoff *legionHandedOff
	unread  error
}

var errKeyedLookupFailed = errors.New("the keyed send lookup failed")

func readKeyedCopy(ctx context.Context, reader storedReader, item contracts.Envelope, seq uint64) (*keyedRepeat, error) {
	ctx = bus.WithStoredReadOwner(ctx, bus.AgentReadOwner, agentSubjectSession(item.Topic))
	stored, err := readStoredAt(ctx, reader, ">", seq)
	session := sessionNamedBy(item.Topic)
	copied := stored.Subject == item.Topic || stored.Subject == contracts.LegacyAgentSubject(session) ||
		contracts.DispatchFormFor(stored.Subject, session)
	if err == nil && !copied && !isLegionHandoffSubject(stored.Subject) {
		err = fmt.Errorf("sequence %d holds a message on %s, which is neither a copy for %s nor a hand-off subject", seq, stored.Subject, item.Topic)
	}
	var handoff listenerwire.LegionHandoff
	held := &handoff.Envelope
	var decoded any = &handoff
	if copied {
		held = &contracts.Envelope{}
		decoded = held
	}
	if err == nil {
		if decodeErr := json.Unmarshal(stored.Data, decoded); decodeErr != nil {
			err = fmt.Errorf("decode sequence %d of %s: %v", seq, stored.Subject, contracts.DecodeFault(decodeErr))
		}
	}
	if err == nil && held.DedupeKey != item.DedupeKey {
		err = fmt.Errorf("sequence %d of %s holds dedupe key %q, not %q", seq, stored.Subject, held.DedupeKey, item.DedupeKey)
	}
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errStoredCopyUnread, err)
	}
	repeat := &keyedRepeat{held: *held}
	if !copied {
		repeat.handoff = &legionHandedOff{LegionHandoff: handoff, subject: stored.Subject, ack: bus.StoredAck{Sequence: seq, Duplicate: true}}
	}
	return repeat, nil
}

func lookUpKeyedRepeat(ctx context.Context, r *http.Request, w http.ResponseWriter, d *listenerDeps, record *requestRecord, item *contracts.Envelope, sender requestSender, expectsReply json.RawMessage, keyed string, unseen bool) (repeat *keyedRepeat, answered bool) {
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
	lookup := func() (bus.StoredAck, error) {
		seq, found, err := d.client.StoredUnderID(ctx, lane, keyed)
		return bus.StoredAck{Sequence: seq, Duplicate: found}, err
	}
	var ack bus.StoredAck
	var err error
	if unseen {
		if ack, err = lookup(); errors.Is(err, bus.ErrDuplicateInProcess) {
			err = nil
		}
	} else {
		ack, err = publishPastInProcess(ctx, clock.Real(), lookup)
	}
	if err != nil {
		record.refuseBusUnavailable(w, fmt.Errorf("%w: %w", errKeyedLookupFailed, err))
		return nil, true
	}
	if !ack.Duplicate || unseen {
		return nil, false
	}
	repeat, err = readKeyedCopy(ctx, d.client, *item, ack.Sequence)
	record.charge.forgive()
	if err != nil {
		return &keyedRepeat{unread: err}, false
	}
	if repeat.handoff == nil {
		return repeat, false
	}
	recipient, answers := storedHandoffRecipient(ctx, r, d, *item, repeat.handoff)
	if !answers {
		return repeat, false
	}
	duplicate := record.answerStored(item, repeat.held, sender)
	record.accept(w, handoffSendResponse(*item, expectsReply, recipient, duplicate))
	return nil, true
}

const lookupLaneWarningLimit = 4096

type lookupLaneWarnings struct {
	mu    sync.Mutex
	lanes map[[sha256.Size]byte]struct{}
	order [lookupLaneWarningLimit][sha256.Size]byte
	next  int
}

func (w *lookupLaneWarnings) first(lane string) bool {
	if w == nil {
		return true
	}
	digest := sha256.Sum256([]byte(lane))
	w.mu.Lock()
	defer w.mu.Unlock()
	if _, recorded := w.lanes[digest]; recorded {
		return false
	}
	if w.lanes == nil {
		w.lanes = make(map[[sha256.Size]byte]struct{}, lookupLaneWarningLimit)
	}
	if len(w.lanes) == len(w.order) {
		delete(w.lanes, w.order[w.next])
	}
	w.lanes[digest] = struct{}{}
	w.order[w.next] = digest
	w.next = (w.next + 1) % len(w.order)
	return true
}
