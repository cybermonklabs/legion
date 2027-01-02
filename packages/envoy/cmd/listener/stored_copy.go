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

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/copyrules"
	"github.com/sjawhar/envoy/internal/logging"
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
	passedSession            bool
}

func senderOf(r *http.Request, item contracts.Envelope) requestSender {
	sender := requestSender{eventID: item.EventID, source: item.Source, session: item.SourceSession, readsKeyTaken: readsKeyTaken(r), repeats: passedRepeat(r.Context(), item)}
	sender.passedSession = r.Context().Value(passedKindKey{}) == native.RoleCallerSession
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
	switch {
	case s.readsBack(held, asked):
		held.HolderEpoch = asked.HolderEpoch
		return s.authorization.envelope(held)
	case s.own(held, asked) && sameMessage(held, asked):
		return s.authorization.envelope(storedAs(asked, held))
	case s.readsKeyTaken:
		return storedAs(contracts.Envelope{Topic: asked.Topic, DedupeKey: held.DedupeKey}, held)
	}
	return s.authorization.envelope(asked)
}

func (s requestSender) own(held, asked contracts.Envelope) bool {
	return s.sent(held) && (!s.passedSession || sameSend(asked, held)) && sameMessage(held, asked) || s.repeats != nil && s.repeats(held)
}

func (s requestSender) readsBack(held, asked contracts.Envelope) bool {
	return held.EventID == s.eventID || s.own(held, asked) && s.authorization.names(held.SourceSession) && s.authorization.reads(held.Topic)
}

func storedAs(item, held contracts.Envelope) contracts.Envelope {
	item.EventID, item.IssuedAt, item.ExpiresAt, item.KeptAt, item.ExpectsReply = held.EventID, held.IssuedAt, held.ExpiresAt, held.KeptAt, held.ExpectsReply
	return item
}

func (s requestSender) sent(held contracts.Envelope) bool {
	return !s.daemon && held.Source == s.source && held.SourceSession == s.session &&
		(!s.proven || held.SourceSession == s.tokenSession)
}

func sameMessage(held, asked contracts.Envelope) bool {
	return sameTopic(held.Topic, asked.Topic) && held.PayloadSummary == asked.PayloadSummary && held.Payload == asked.Payload
}

func sameTopic(held, asked string) bool {
	if held == asked {
		return true
	}
	if session := contracts.SubjectSession(held); session != "" {
		return session == contracts.SubjectSession(asked)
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
		if !errors.Is(err, errStoredCopyRefused) {
			err = fmt.Errorf("%w: %w", errStoredCopyUnread, err)
		}
		return contracts.Envelope{}, bus.StoredMessage{}, err
	}
	held, err := decodeStoredCopy(stored, subject, seq, item.DedupeKey)
	if err != nil {
		return contracts.Envelope{}, bus.StoredMessage{}, err
	}
	return held, stored, nil
}

func decodeStoredFrame(stored bus.StoredMessage, subject string, seq uint64) (contracts.Envelope, error) {
	frame, refusal := copyrules.ReadStoredFrame(stored.Subject, stored.Data)
	if refusal != "" {
		return contracts.Envelope{}, fmt.Errorf("%w: sequence %d of %s: %s", errStoredCopyRefused, seq, subject, refusal)
	}
	held, err := roleframe.DecodeEnvelope(frame.Data())
	if err != nil {
		return contracts.Envelope{}, fmt.Errorf("%w: decode sequence %d of %s: %v", errStoredCopyRefused, seq, subject, err)
	}
	return held, nil
}

func decodeStoredCopy(stored bus.StoredMessage, subject string, seq uint64, dedupeKey string) (contracts.Envelope, error) {
	held, err := decodeStoredFrame(stored, subject, seq)
	if err != nil {
		return contracts.Envelope{}, err
	}
	if held.DedupeKey != dedupeKey {
		return contracts.Envelope{}, fmt.Errorf("%w: sequence %d of %s holds dedupe key %q, not %q",
			errStoredCopyOtherKey, seq, subject, held.DedupeKey, dedupeKey)
	}
	return held, nil
}

func readCopyAt(ctx context.Context, reader copyReader, subject string, seq uint64) (bus.StoredMessage, error) {
	agent, session := subject, contracts.SubjectSession(subject)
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
		err = fmt.Errorf("%w: the message at sequence %d is on another subject than %s", errStoredCopyRefused, seq, subject)
	}
	return stored, err
}

type keyedRepeat struct {
	held    contracts.Envelope
	handoff *legionHandedOff
	unread  error
}

var errKeyedLookupFailed = errors.New("the keyed send lookup failed")

func readKeyedCopy(ctx context.Context, reader storedReader, item contracts.Envelope, seq uint64) (*keyedRepeat, error) {
	ctx = bus.WithStoredReadOwner(ctx, bus.AgentReadOwner, agentSubjectSession(item.Topic))
	stored, err := readStoredAt(ctx, reader, ">", seq)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errStoredCopyUnread, err)
	}
	session := contracts.SubjectSession(item.Topic)
	switch {
	case stored.Subject == item.Topic || stored.Subject == contracts.LegacyAgentSubject(session) || contracts.DispatchFormFor(stored.Subject, session):
		held, err := decodeStoredCopy(stored, stored.Subject, seq, item.DedupeKey)
		if err != nil {
			return nil, err
		}
		return &keyedRepeat{held: held}, nil
	case isLegionHandoffSubject(stored.Subject):
		handoff, err := readStoredHandoff(stored, seq, item.DedupeKey)
		if err != nil {
			return nil, err
		}
		return storedHandoffRepeat(handoff, stored.Subject, seq), nil
	default:
		return nil, fmt.Errorf("%w: sequence %d holds a message on %s, which is neither a copy for %s nor a hand-off subject", errStoredCopyRefused, seq, stored.Subject, item.Topic)
	}
}

func storedHandoffRepeat(handoff listenerwire.LegionHandoff, subject string, seq uint64) *keyedRepeat {
	return &keyedRepeat{held: handoff.Envelope, handoff: &legionHandedOff{LegionHandoff: handoff, subject: subject, ack: bus.StoredAck{Sequence: seq, Duplicate: true}}}
}

func readStoredHandoff(stored bus.StoredMessage, seq uint64, dedupeKey string) (listenerwire.LegionHandoff, error) {
	refused := func(err error) (listenerwire.LegionHandoff, error) {
		return listenerwire.LegionHandoff{}, fmt.Errorf("%w: decode sequence %d of %s: %v", errStoredCopyRefused, seq, stored.Subject, err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(stored.Data, &fields); err != nil {
		return refused(contracts.DecodeFault(err))
	}
	keys := 0
	if err := roleframe.EachTopLevelField(stored.Data, func(_, _ []byte) { keys++ }); err != nil {
		return refused(err)
	}
	if keys != len(fields) {
		return refused(roleframe.ErrAmbiguousKey)
	}
	var handoff listenerwire.LegionHandoff
	for _, field := range []struct {
		key  string
		into *string
	}{
		{"original_topic", &handoff.OriginalTopic},
		{"target_session", &handoff.TargetSession},
		{"role_token", &handoff.RoleToken},
		{"project", &handoff.Project},
	} {
		text, err := roleframe.FieldText(field.key, fields[field.key])
		if err != nil {
			return refused(err)
		}
		*field.into = text
	}
	envelope := stored
	envelope.Data = fields["envelope"]
	held, err := decodeStoredCopy(envelope, stored.Subject, seq, dedupeKey)
	if err != nil {
		return listenerwire.LegionHandoff{}, err
	}
	handoff.Envelope = held
	return handoff, nil
}

func storedRepeat(ctx context.Context, d *listenerDeps, logger *logging.Logger, item contracts.Envelope, keyed string, unseen bool) (*keyedRepeat, error) {
	lane := bus.ExceptionTopicPrefix + item.Topic
	if d.client.UndeployedRefusal(ctx, lane) != nil {
		if d.lookupLaneWarnings.first(lane) {
			logger.Warn("listener skipped a keyed send lookup because the deployed stream does not capture its lane",
				slog.String("lane", lane))
		}
		return nil, nil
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
		return nil, fmt.Errorf("%w: %w", errKeyedLookupFailed, err)
	}
	if !ack.Duplicate || unseen {
		return nil, nil
	}
	repeat, err := readKeyedCopy(ctx, d.client, item, ack.Sequence)
	if err != nil {
		return &keyedRepeat{unread: err}, nil
	}
	return repeat, nil
}

func lookUpKeyedRepeat(ctx context.Context, r *http.Request, w http.ResponseWriter, d *listenerDeps, record *requestRecord, item *contracts.Envelope, sender requestSender, expectsReply json.RawMessage, keyed string, unseen bool) (repeat *keyedRepeat, answered bool) {
	if keyed == "" {
		return nil, false
	}
	repeat, err := storedRepeat(ctx, d, record.logger, *item, keyed, unseen)
	if err != nil {
		record.refuseBusUnavailable(w, err)
		return nil, true
	}
	if repeat == nil {
		return nil, false
	}
	record.charge.forgive()
	if answerStoredHandoff(ctx, r, w, d, record, item, sender, expectsReply, repeat) {
		return nil, true
	}
	return repeat, false
}

func answerStoredHandoff(ctx context.Context, r *http.Request, w http.ResponseWriter, d *listenerDeps, record *requestRecord, item *contracts.Envelope, sender requestSender, expectsReply json.RawMessage, repeat *keyedRepeat) bool {
	if repeat == nil || repeat.handoff == nil {
		return false
	}
	recipient, answers := storedHandoffRecipient(ctx, d, edgeScopeOf(r, nil), d.privateProjects.holdOf(r), *item, repeat.handoff)
	if !answers {
		return false
	}
	duplicate := record.answerStored(item, repeat.held, sender)
	record.accept(w, handoffSendResponse(*item, expectsReply, recipient, duplicate))
	return true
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
