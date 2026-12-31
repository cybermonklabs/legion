package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/copyrules"
	"github.com/sjawhar/envoy/internal/roleframe"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

var errStoredCopyUnread = errors.New("no stored copy read")
var errStoredCopyRefused = fmt.Errorf("%w: the listener refuses the copy", errStoredCopyUnread)
var errStoredCopyOtherKey = fmt.Errorf("%w: it holds another message", errStoredCopyRefused)

type storedPublish func(ctx context.Context, item contracts.Envelope) (bus.StoredAck, error)

type storedReader interface {
	StoredMessageAt(ctx context.Context, subject string, seq uint64) (bus.StoredMessage, error)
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
	repeats                  func(held contracts.Envelope) bool
	authorization            *mailAuthorization
	daemon                   bool
}

func senderOf(r *http.Request, item contracts.Envelope) requestSender {
	sender := requestSender{eventID: item.EventID, source: item.Source, session: item.SourceSession, readsKeyTaken: readsKeyTaken(r), repeats: passedRepeat(r.Context(), item)}
	sender.authorization = mailAuthorizationOf(r.Context())
	if caller, ok := brokerCaller(r); ok {
		sender.proven, sender.tokenSession = true, caller.Session
		if daemonCaller(r) {
			sender.daemon = true
			sender.repeats = func(held contracts.Envelope) bool {
				return (held.SourceSession == caller.Session || contracts.IsLegionDaemonKey(item.DedupeKey) && namesNoOtherSender(held, caller.Session)) && sameSend(item, held)
			}
		}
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
	own := s.sent(held) || s.repeats != nil && s.repeats(held)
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
	return !s.daemon && held.SourceSession != "" && held.Source == s.source && held.SourceSession == s.session &&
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
	ack, err := publishPastInProcess(ctx, clock.Real(), func() (bus.StoredAck, error) { return publish(ctx, *item) })
	record.charge.published(ack, err)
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
	held, stored, err := heldCopyAt(ctx, reader, subject, seq)
	if err == nil && held.DedupeKey != item.DedupeKey {
		return contracts.Envelope{}, bus.StoredMessage{}, fmt.Errorf("%w: sequence %d of %s holds dedupe key %q, not %q",
			errStoredCopyOtherKey, seq, subject, held.DedupeKey, item.DedupeKey)
	}
	return held, stored, err
}

func heldCopyAt(ctx context.Context, reader copyReader, subject string, seq uint64) (contracts.Envelope, bus.StoredMessage, error) {
	stored, err := readCopyAt(ctx, reader, subject, seq)
	if err != nil {
		if !errors.Is(err, errStoredCopyRefused) {
			err = fmt.Errorf("%w: %w", errStoredCopyUnread, err)
		}
		return contracts.Envelope{}, bus.StoredMessage{}, err
	}
	frame, refusal := copyrules.ReadStoredFrame(stored.Subject, stored.Data)
	if refusal != "" {
		return contracts.Envelope{}, bus.StoredMessage{}, fmt.Errorf("%w: sequence %d of %s: %s", errStoredCopyRefused, seq, subject, refusal)
	}
	held, err := roleframe.DecodeEnvelope(frame.Data())
	if err != nil {
		return contracts.Envelope{}, bus.StoredMessage{}, fmt.Errorf("%w: decode sequence %d of %s: %v", errStoredCopyRefused, seq, subject, err)
	}
	return held, stored, nil
}

func readCopyAt(ctx context.Context, reader copyReader, subject string, seq uint64) (bus.StoredMessage, error) {
	agent, session := subject, sessionNamedBy(subject)
	onForm := contracts.DispatchFormFor(subject, session)
	if seq == 0 || !onForm && !strings.HasPrefix(subject, contracts.AgentTopicPrefix) {
		return storedMessageOn(ctx, reader, subject, seq)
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
		return bus.StoredMessage{}, fmt.Errorf("%w: the stream holds no copy for %s at sequence %d", errStoredCopyRefused, subject, seq)
	}
	return stored, nil
}

func readStoredAt(ctx context.Context, reader storedReader, subject string, seq uint64) (bus.StoredMessage, error) {
	if seq == 0 {
		return bus.StoredMessage{}, fmt.Errorf("the stream's duplicate verdict on %s named no sequence", subject)
	}
	stored, err := reader.StoredMessageAt(ctx, subject, seq)
	if err != nil {
		return bus.StoredMessage{}, fmt.Errorf("read sequence %d of %s: %w", seq, subject, err)
	}
	return stored, nil
}

func storedMessageOn(ctx context.Context, reader storedReader, subject string, seq uint64) (bus.StoredMessage, error) {
	stored, err := readStoredAt(ctx, reader, subject, seq)
	if err == nil && stored.Subject != subject {
		err = fmt.Errorf("the message at sequence %d is on another subject than %s", seq, subject)
	}
	return stored, err
}
