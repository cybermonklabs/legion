package catchup

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// A session context's records and the operations that store them: its registration, follows,
// unfollows and retirement, each a context record on the context's own subject of
// ENVOY_NOTIFICATIONS (native.ContextSubject) that holds the context's whole accepted state, and
// the rule in force by which the tail check, the admission count and the merged view read those
// records (recordInForce). Each record carries no Nats-Msg-Id and is stored conditional on the last
// sequence the service read (writeRecord): a registration on the last over every context subject
// of its session, which serializes the session's admissions on every replica; a follow, an
// unfollow and a retirement on the context's own subject. Each operation is a change whose request
// names its change id, which its record keeps: a retry of a change finds that record by the id
// (changeRecord) and is answered from it, so a change whose record is retained takes effect once,
// whatever changes came after it. Each change is answered with its commit answer
// (native.ContextCommitAnswer, commitAnswer).

const (
	// contextOperationWait bounds one context operation, its reads, writes and retries included:
	// an operation not done by then is answered unavailable.
	contextOperationWait = 10 * time.Second
	// recordAttemptWait is how long one conditional write of a record waits for the stream's
	// acknowledgement; a write not acknowledged by then is resolved by reading its subject.
	recordAttemptWait = 3 * time.Second
)

// refusedError is an operation or a read the service refuses with refusal, which it answers in
// place of a result: a context whose subject holds no record, or whose record in force is a
// retirement, among them.
type refusedError struct {
	refusal *listenerwire.CatchupRefusal
}

func (e *refusedError) Error() string {
	return "catch-up refuses the request: " + string(e.refusal.Code)
}

// refusedWith is the refusedError of code, which carries nothing more.
func refusedWith(code listenerwire.CatchupRefusalCode) error {
	return &refusedError{&listenerwire.CatchupRefusal{Code: code}}
}

// retired is the refusal of a request of a context whose record in force, at seq, is a
// retirement: the service's or an owner's.
func retired(seq uint64) error {
	return &refusedError{&listenerwire.CatchupRefusal{Code: listenerwire.CatchupRefusalRetired, RetirementSeq: &seq}}
}

// contextFilter is the subject filter over every context subject of session sid, whose last
// sequence a registration is conditional on.
func contextFilter(sid string) string {
	return native.ContextPrefix + sid + ".*"
}

// contextState is a context subject's state by the rule in force.
type contextState struct {
	// record is the record in force and seq its sequence; held is false when the subject holds
	// no record in force: no record at all, or only owner's retirements that take no effect.
	record listenerwire.CatchupContextRecord
	seq    uint64
	held   bool
	// last is the subject's last sequence, 0 when it holds no message: the sequence a write
	// conditional on the subject names.
	last uint64
}

// isRetired reports whether the record in force is a retirement, the service's or an owner's.
func (c contextState) isRetired() bool {
	return c.held && (c.record.Kind == listenerwire.CatchupContextRetirement || c.record.Kind == listenerwire.CatchupContextOwnerRetirement)
}

// registered reports whether the context is registered: its record in force is a registration,
// a follow or an unfollow.
func (c contextState) registered() bool {
	return c.held && !c.isRetired()
}

// refusal is the refusal of an operation of a context that is not registered: unknown for a
// subject with no record in force, retired naming the retirement in force; nil for a registered
// context.
func (c contextState) refusal() error {
	switch {
	case !c.held:
		return refusedWith(listenerwire.CatchupRefusalUnknown)
	case c.isRetired():
		return retired(c.seq)
	}
	return nil
}

// registrationSeq is the sequence of the registration in force of a registered context: the
// record in force's own when it is the registration, else the registration it names.
func (c contextState) registrationSeq() uint64 {
	if c.record.Kind == listenerwire.CatchupContextRegistration {
		return c.seq
	}
	return *c.record.RegistrationSeq
}

// commit is the commit answer of change whose record is c's record in force (commitAnswer).
func (c contextState) commit(change string) native.ContextCommitAnswer {
	return commitAnswer(change, c.seq, c.registrationSeq(), c.record)
}

// commitAnswer is the commit answer of change, whose record landed at seq in ENVOY_NOTIFICATIONS,
// under the registration at registrationSeq: its registration_stream and its watermark pair, the
// tail and time it captured before its record, are record's, since every record repeats them from
// its registration. It names nothing of the stream as it stands now, so a retry answers the same.
func commitAnswer(change string, seq, registrationSeq uint64, record listenerwire.CatchupContextRecord) native.ContextCommitAnswer {
	return native.ContextCommitAnswer{
		Change:             change,
		Seq:                seq,
		RegistrationSeq:    registrationSeq,
		RegistrationStream: record.RegistrationStream,
		Watermark:          native.ContextWatermark{Seq: record.TailSeq, At: record.TailAt},
	}
}

// registrationStream is the registration_stream of a registration whose record lands in
// ENVOY_NOTIFICATIONS under the stream identity identity: the identity's SHA-256, as 64 lowercase
// hexadecimal characters.
func registrationStream(identity string) string {
	sum := sha256.Sum256([]byte(identity))
	return hex.EncodeToString(sum[:])
}

// changeRecord is the record that the change change, of kind, stored on subject, the record subject
// of context cid of session sid whose state is state, as the state of that record: the record in
// force when it is that change's, else the first record that names change and kind from the
// registration in force up to the record in force, read forward at the leader of
// ENVOY_NOTIFICATIONS, one read for each record there. So a change whose record is in force costs no
// read beyond the record in force, nor does a new change of a context whose record in force is its
// registration. found is false when no such record holds the change: it was never stored, its
// record has left the stream, or it was stored under an earlier registration of the context, which
// registered again since, and is decided again on the state in force, as a change whose record has
// left the stream is. A subject with no record in force holds no record of any change, since only an
// owner's retirement, which names none, can stand there without one.
func (s *Service) changeRecord(ctx context.Context, subject, sid, cid string, state contextState, kind listenerwire.CatchupContextRecordKind, change string) (contextState, bool, error) {
	if !state.held {
		return contextState{}, false, nil
	}
	if state.record.Kind == kind && state.record.Change == change {
		return state, true, nil
	}
	for next := state.registrationSeq(); next < state.seq; {
		msg, err := s.store.NextBySubject(ctx, bus.Stream, subject, next)
		if errors.Is(err, bus.ErrNoMessage) {
			break
		}
		if err != nil {
			return contextState{}, false, fmt.Errorf("read the records of %s from %d: %w", subject, next, err)
		}
		if msg.Sequence >= state.seq {
			break
		}
		record, err := contextRecordOf(msg, sid, cid)
		if err != nil {
			return contextState{}, false, err
		}
		if record.Kind == kind && record.Change == change {
			return contextState{record: record, seq: msg.Sequence, held: true, last: state.last}, true, nil
		}
		next = msg.Sequence + 1
	}
	return contextState{}, false, nil
}

// contextStateOf is the state of context cid of session sid (recordInForce).
func (s *Service) contextStateOf(ctx context.Context, sid, cid string) (contextState, error) {
	subject, err := native.ContextSubject(sid, cid)
	if err != nil {
		return contextState{}, err
	}
	return s.recordInForce(ctx, subject, sid, cid)
}

// recordInForce is the state of a context's subject, read at the leader of ENVOY_NOTIFICATIONS:
// its last sequence, and its record in force, which is the newest record, except an owner's
// retirement whose named sequence is not the record just before it, which takes no effect, so the
// record before it is in force, by the same rule. A subject that holds no record, or only owner's
// retirements that take no effect, holds none in force. The uncontended read is one message get
// of the subject's newest record.
func (s *Service) recordInForce(ctx context.Context, subject, sid, cid string) (contextState, error) {
	msg, err := s.store.LastBySubject(ctx, bus.Stream, subject)
	if errors.Is(err, bus.ErrNoMessage) {
		return contextState{}, nil
	}
	if err != nil {
		return contextState{}, fmt.Errorf("read the newest record of %s: %w", subject, err)
	}
	state := contextState{last: msg.Sequence}
	for {
		record, err := contextRecordOf(msg, sid, cid)
		if err != nil {
			return contextState{}, err
		}
		if record.Kind != listenerwire.CatchupContextOwnerRetirement {
			state.record, state.seq, state.held = record, msg.Sequence, true
			return state, nil
		}
		named := *record.NamedSeq
		// The record just before the retirement is at or after the record it names, when the
		// subject holds one there; else it is before that sequence.
		from := uint64(1)
		if named < msg.Sequence {
			from = named
		}
		before, err := s.recordBefore(ctx, subject, from, msg.Sequence)
		if err == nil && before == nil && from > 1 {
			before, err = s.recordBefore(ctx, subject, 1, from)
		}
		if err != nil {
			return contextState{}, err
		}
		if before == nil {
			return state, nil
		}
		if before.Sequence == named {
			state.record, state.seq, state.held = record, msg.Sequence, true
			return state, nil
		}
		msg = *before
	}
}

// recordBefore is the newest message of subject in ENVOY_NOTIFICATIONS at or after from and below
// seq, read forward at the stream's leader, one read for each message of the subject there; nil
// when the subject holds none there.
func (s *Service) recordBefore(ctx context.Context, subject string, from, seq uint64) (*bus.SubjectMessage, error) {
	var last *bus.SubjectMessage
	for next := from; next < seq; {
		msg, err := s.store.NextBySubject(ctx, bus.Stream, subject, next)
		if errors.Is(err, bus.ErrNoMessage) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("read the records of %s from %d: %w", subject, next, err)
		}
		if msg.Sequence >= seq {
			break
		}
		last, next = &msg, msg.Sequence+1
	}
	return last, nil
}

// contextRecordOf is the context record msg holds, refused unless it decodes as one of session sid
// and context cid.
func contextRecordOf(msg bus.SubjectMessage, sid, cid string) (listenerwire.CatchupContextRecord, error) {
	record, err := listenerwire.DecodeCatchup[listenerwire.CatchupContextRecord](msg.Data)
	if err != nil {
		return record, fmt.Errorf("the message %d of %s is no context record: %w", msg.Sequence, msg.Subject, err)
	}
	if record.SessionID != sid || record.ContextID != cid {
		return record, fmt.Errorf("the record %d of %s names session %s and context %s", msg.Sequence, msg.Subject, record.SessionID, record.ContextID)
	}
	return record, nil
}

// sessionState is every context of a session that holds a record, each with its state by the
// rule in force, and the last sequence over the session's context subjects (contextFilter).
type sessionState struct {
	last     uint64
	contexts map[string]contextState
}

// registered counts the session's registered contexts: admission's count, by the rule in force.
func (st sessionState) registered() int {
	n := 0
	for _, state := range st.contexts {
		if state.registered() {
			n++
		}
	}
	return n
}

// ids is the id of each context of the session that holds a record, in bytewise order.
func (st sessionState) ids() []string {
	ids := make([]string, 0, len(st.contexts))
	for cid := range st.contexts {
		ids = append(ids, cid)
	}
	slices.Sort(ids)
	return ids
}

// sessionContexts reads, at the leader of ENVOY_NOTIFICATIONS, the last sequence over every
// context subject of session sid first, then the subjects that hold a record (the stream's state
// with the subjects under contextFilter, every page of them) and each one's state (recordInForce).
// A record stored after the first read makes a registration conditional on that sequence refused,
// so a decision on these reads is never stored over a newer record of the session.
func (s *Service) sessionContexts(ctx context.Context, sid string) (sessionState, error) {
	filter := contextFilter(sid)
	state := sessionState{contexts: map[string]contextState{}}
	newest, err := s.store.LastBySubject(ctx, bus.Stream, filter)
	if errors.Is(err, bus.ErrNoMessage) {
		return state, nil
	}
	if err != nil {
		return sessionState{}, fmt.Errorf("read the newest context record of session %s: %w", sid, err)
	}
	state.last = newest.Sequence
	status, err := s.store.StreamStatus(ctx, bus.Stream, filter)
	if err != nil {
		return sessionState{}, fmt.Errorf("read the context subjects of session %s: %w", sid, err)
	}
	for subject := range status.Subjects {
		cid, ok := strings.CutPrefix(subject, native.ContextPrefix+sid+".")
		if !ok || !native.ValidContextID(cid) {
			continue
		}
		cs, err := s.recordInForce(ctx, subject, sid, cid)
		if err != nil {
			return sessionState{}, err
		}
		state.contexts[cid] = cs
	}
	return state, nil
}

// writeRecord stores record on subject with no Nats-Msg-Id, conditional on last, the last sequence
// the service read of filter, or of subject itself where filter is empty
// (bus.Client.PublishIfLastSubjectSequence), and answers the sequence it is stored at. stored is false
// when a write landed after that read: the caller reads again and decides on the newer record. A
// write whose acknowledgement does not come within recordAttemptWait, or that fails otherwise, is
// resolved by reading the subject: it is stored when the subject's newest record is this one, of
// its kind and change id, and otherwise the caller reads again, whose conditional write the stream
// refuses should this one land after all, and whose search for its change id then finds it.
func (s *Service) writeRecord(ctx context.Context, subject string, record listenerwire.CatchupContextRecord, filter string, last uint64) (uint64, bool, error) {
	data, err := listenerwire.EncodeCatchup(record)
	if err != nil {
		return 0, false, fmt.Errorf("encode the %s record of %s: %w", record.Kind, subject, err)
	}
	s.hooks.recordWrites(ctx, subject)
	attempt, cancel := context.WithTimeout(ctx, recordAttemptWait)
	seq, err := s.store.PublishIfLastSubjectSequence(attempt, bus.Stream, bus.SubjectWrite{Subject: subject, Data: data}, filter, last)
	cancel()
	switch {
	case err == nil:
		return seq, true, nil
	case errors.Is(err, bus.ErrWrongLastSequence):
		return 0, false, nil
	case ctx.Err() != nil:
		return 0, false, ctx.Err()
	}
	s.logger.Info("catch-up reads back a context record whose store it could not confirm", "subject", subject, "kind", record.Kind, "change", record.Change, "error", err)
	newest, err := s.store.LastBySubject(ctx, bus.Stream, subject)
	if errors.Is(err, bus.ErrNoMessage) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("read back the newest record of %s: %w", subject, err)
	}
	stored, err := listenerwire.DecodeCatchup[listenerwire.CatchupContextRecord](newest.Data)
	if err == nil && stored.Kind == record.Kind && stored.Change == record.Change {
		return newest.Sequence, true, nil
	}
	return 0, false, nil
}

// operationRefusal is the refusal a context operation that failed with err answers: the refusal
// of a refusedError, or unavailable, logged, for an operation whose reads or writes failed or did
// not end within contextOperationWait.
func (s *Service) operationRefusal(err error, subject, requestID string) *listenerwire.CatchupRefusal {
	if refused := (*refusedError)(nil); errors.As(err, &refused) {
		return refused.refusal
	}
	s.logger.Warn("catch-up answered a context operation unavailable: its reads or writes failed", "subject", subject, "request_id", requestID, "error", err)
	return unavailableRefusal()
}

// topicRefusal is the refusal of the first of topics that session sid may not follow, naming it:
// restricted_lane for a lane the native path keeps from every session (restrictedLane: the CI
// lane, Envoy's own families and the daemon's agent-input family), and private_subject for another
// session's private subject or a wildcard that reaches one (bus.ReachesPrivateStreamSubject, read
// with no roles, since the service holds none of the session's). nil when every topic may be
// followed.
func topicRefusal(sid string, topics []string) *listenerwire.CatchupRefusal {
	for _, topic := range topics {
		switch {
		case restrictedLane(topic):
			return &listenerwire.CatchupRefusal{Code: listenerwire.CatchupRefusalRestrictedLane, Subject: topic}
		case bus.ReachesPrivateStreamSubject(sid, topic, nil):
			return &listenerwire.CatchupRefusal{Code: listenerwire.CatchupRefusalPrivateSubject, Subject: topic}
		}
	}
	return nil
}

// serveRegister is the register endpoint, envoy.catchup.v1.register.session.<sid>.<ctx>: the
// request subject fixes the session and the context, and the context must be the hash of the
// scope, read_only and projects the request supplies (native.ContextID), else it is refused
// scope_mismatch, so no registration names another context to replace or retire. A topic the
// session may not follow is refused with its cause (topicRefusal); the codec has already refused
// more than listenerwire.CatchupTopicsMax topics. Every other registration is register's. A
// request with no reply subject has no one to answer, and is not taken.
func (s *Service) serveRegister(ctx context.Context, req *bus.ServiceRequest, request listenerwire.CatchupRegisterRequest) (listenerwire.CatchupRegisterAnswer, bool) {
	refuse := func(refusal *listenerwire.CatchupRefusal) (listenerwire.CatchupRegisterAnswer, bool) {
		return listenerwire.CatchupRegisterAnswer{RequestID: request.RequestID, Refusal: refusal}, true
	}
	sid, cid, ok := sessionContext(req.Subject(), listenerwire.CatchupVerbRegister)
	if !ok {
		return refuse(badRequest())
	}
	if req.Reply() == "" {
		return listenerwire.CatchupRegisterAnswer{}, false
	}
	if hashed, err := native.ContextID(sid, request.Scope, request.ReadOnly, request.Projects); err != nil || hashed != cid {
		return refuse(&listenerwire.CatchupRefusal{Code: listenerwire.CatchupRefusalScopeMismatch})
	}
	if refusal := topicRefusal(sid, request.Topics); refusal != nil {
		return refuse(refusal)
	}
	ctx, cancel := context.WithTimeout(ctx, contextOperationWait)
	defer cancel()
	result, err := s.register(ctx, sid, cid, request)
	if err != nil {
		return refuse(s.operationRefusal(err, req.Subject(), request.RequestID))
	}
	return listenerwire.CatchupRegisterAnswer{RequestID: request.RequestID, Result: &result}, true
}

// register admits context cid of session sid. It reads the session's verified transition history
// first (readProfile), then captures the pair the registration keeps, the mailbox stream's identity
// and tail and the service's time read just before them (captureTail), before its record. Then, on
// the session's context records as they stand (sessionContexts): a registration whose change id a
// registration record of the context holds (changeRecord) is answered from that record and nothing
// is stored, so a retry of a registration whose answer was lost returns that registration's own
// commit and pair, though another registration replaced it since; a context already registered
// under another change is answered with its registration in force and nothing is stored; a moved
// session's registration passes the transfer gate (admitTransfer); a registration past
// Settings.ContextCap registered contexts is refused too_many_contexts; and every other one stores
// its registration record, conditional on the last sequence over the session's context subjects. A
// record of the session stored after that read makes the write refused, and register decides again
// on the newer records, so two registrations racing for the last slot, on one replica or two,
// cannot both take it.
//
// The record keeps its registration_stream: the SHA-256 of ENVOY_NOTIFICATIONS' identity, read at
// the stream's leader just before the write (notificationsIdentity), the identity the record lands
// under unless a restore of the stream comes between the read and the write. Every later record of
// the context repeats it, and every answer takes it from the record, never from the stream's
// identity at the answer.
func (s *Service) register(ctx context.Context, sid, cid string, request listenerwire.CatchupRegisterRequest) (listenerwire.CatchupRegisterResult, error) {
	gate, err := s.readProfile(ctx, sid)
	if err != nil {
		return listenerwire.CatchupRegisterResult{}, err
	}
	pair, err := s.captureTail(ctx)
	if err != nil {
		return listenerwire.CatchupRegisterResult{}, err
	}
	subject, err := native.ContextSubject(sid, cid)
	if err != nil {
		return listenerwire.CatchupRegisterResult{}, err
	}
	for {
		session, err := s.sessionContexts(ctx, sid)
		if err != nil {
			return listenerwire.CatchupRegisterResult{}, err
		}
		own := session.contexts[cid]
		retried, found, err := s.changeRecord(ctx, subject, sid, cid, own, listenerwire.CatchupContextRegistration, request.Change)
		switch {
		case err != nil:
			return listenerwire.CatchupRegisterResult{}, err
		case found:
			return s.registrationResult(ctx, sid, request.Change, retried.record, retried.seq, pair.identity, session.ids())
		case own.registered():
			return s.registrationResult(ctx, sid, request.Change, own.record, own.registrationSeq(), pair.identity, session.ids())
		}
		var transfer *native.TransferRegistration
		if gate.moved {
			if transfer, err = s.admitTransfer(ctx, sid, gate.transferID); err != nil {
				return listenerwire.CatchupRegisterResult{}, err
			}
		}
		if session.registered() >= s.settings.ContextCap {
			return listenerwire.CatchupRegisterResult{}, refusedWith(listenerwire.CatchupRefusalTooManyContexts)
		}
		notifications, err := s.notificationsIdentity(ctx)
		if err != nil {
			return listenerwire.CatchupRegisterResult{}, err
		}
		record := listenerwire.CatchupContextRecord{
			SessionID:          sid,
			ContextID:          cid,
			Kind:               listenerwire.CatchupContextRegistration,
			Change:             request.Change,
			Scope:              request.Scope,
			ReadOnly:           request.ReadOnly,
			Projects:           request.Projects,
			Topics:             slices.Sorted(slices.Values(request.Topics)),
			RegistrationStream: registrationStream(notifications),
			MailboxStreamID:    pair.identity,
			TailSeq:            pair.tail,
			TailAt:             pair.at,
		}
		if transfer != nil {
			// An activation follows the subjects its transfer key names, whatever the request asks.
			record.Topics = make([]string, len(transfer.Followed))
			for i, followed := range transfer.Followed {
				record.Topics[i] = followed.Subject
			}
			slices.Sort(record.Topics)
			record.Transfer = transfer
		}
		seq, stored, err := s.writeRecord(ctx, subject, record, contextFilter(sid), session.last)
		if err != nil {
			return listenerwire.CatchupRegisterResult{}, err
		}
		if stored {
			return s.registrationResult(ctx, sid, request.Change, record, seq, pair.identity, session.ids())
		}
	}
}

// registrationResult is the answer of change, the registration whose record is at registrationSeq,
// whose registration_stream, pair and transfer record holds (every later record of the registration
// repeats them): its commit answer (commitAnswer), whose seq and registration_seq are both
// registrationSeq, the identity the pair was captured under, the transfer, and the first watermark
// (firstWatermark) under identity, the mailbox stream identity the request captured, whose sources
// are the pair and the watermark of each of contexts, the session's contexts, whose subject held a
// record before the registration (earlierContexts): the context's own, when it registers again, and
// every earlier context's, whose mailboxes the merged view reads.
func (s *Service) registrationResult(ctx context.Context, sid, change string, record listenerwire.CatchupContextRecord, registrationSeq uint64, identity string, contexts []string) (listenerwire.CatchupRegisterResult, error) {
	sources, err := s.earlierContexts(ctx, sid, contexts, registrationSeq)
	if err != nil {
		return listenerwire.CatchupRegisterResult{}, err
	}
	accountedSeq, accountedAt, err := s.firstWatermark(ctx, sid, record, identity, sources)
	if err != nil {
		return listenerwire.CatchupRegisterResult{}, err
	}
	return listenerwire.CatchupRegisterResult{
		Commit:          commitAnswer(change, registrationSeq, registrationSeq, record),
		MailboxStreamID: record.MailboxStreamID,
		AccountedSeq:    accountedSeq,
		AccountedAt:     accountedAt,
		Transfer:        record.Transfer,
	}, nil
}

// earlierContexts is each of contexts, contexts of session sid, whose subject held a record stored
// before seq, read at the leader of ENVOY_NOTIFICATIONS: a context whose first record is the
// registration at seq, or one after it, is none.
func (s *Service) earlierContexts(ctx context.Context, sid string, contexts []string, seq uint64) ([]string, error) {
	var earlier []string
	for _, cid := range contexts {
		subject, err := native.ContextSubject(sid, cid)
		if err != nil {
			return nil, err
		}
		first, err := s.store.NextBySubject(ctx, bus.Stream, subject, 1)
		if errors.Is(err, bus.ErrNoMessage) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("read the first record of %s: %w", subject, err)
		}
		if first.Sequence < seq {
			earlier = append(earlier, cid)
		}
	}
	return earlier, nil
}

// firstWatermark is a registration's first watermark: the lowest accounted_seq and the oldest
// accounted_at over the pair record keeps and the watermark of each of sources, read from each
// one's position key, each under identity, the current mailbox stream identity. When one of them
// has none under identity (a pair or a position under another identity, a position with no
// watermark yet, or none at all), the first watermark is accounted_seq 0 with no accounted_at,
// which the first read takes as expired. So is an activation's under floor_unknown, whose start is
// a retained start that mail before it may have expired from, so that its first read reports one
// retention gap before its first copy.
func (s *Service) firstWatermark(ctx context.Context, sid string, record listenerwire.CatchupContextRecord, identity string, sources []string) (uint64, time.Time, error) {
	if record.Transfer != nil && record.Transfer.FloorUnknown || record.MailboxStreamID != identity {
		return 0, time.Time{}, nil
	}
	seq, at := record.TailSeq, record.TailAt
	for _, source := range sources {
		position, held, err := s.position(ctx, sid, source)
		if err != nil {
			return 0, time.Time{}, fmt.Errorf("read the position of context %s: %w", source, err)
		}
		if !held || position.MailboxStreamID != identity || position.AccountedAt.IsZero() {
			return 0, time.Time{}, nil
		}
		seq = min(seq, position.AccountedSeq)
		if position.AccountedAt.Before(at) {
			at = position.AccountedAt
		}
	}
	return seq, at, nil
}

// serveFollow is the follow endpoint, envoy.catchup.v1.follow.session.<sid>.<ctx>: the context's
// accepted set gains the request's topics (changeTopics), each refused with its cause when the
// session may not follow it (topicRefusal).
func (s *Service) serveFollow(ctx context.Context, req *bus.ServiceRequest, request listenerwire.CatchupFollowRequest) (listenerwire.CatchupFollowAnswer, bool) {
	answer, owed := s.serveTopics(ctx, req, listenerwire.CatchupVerbFollow, listenerwire.CatchupContextFollow, request.RequestID, request.Change, request.Topics, func(current []string) []string {
		return slices.Compact(slices.Sorted(slices.Values(append(slices.Clone(current), request.Topics...))))
	})
	return listenerwire.CatchupFollowAnswer{RequestID: request.RequestID, Result: answer.Result, Refusal: answer.Refusal}, owed
}

// serveUnfollow is the unfollow endpoint, envoy.catchup.v1.unfollow.session.<sid>.<ctx>: the
// context's accepted set loses the request's topics (changeTopics).
func (s *Service) serveUnfollow(ctx context.Context, req *bus.ServiceRequest, request listenerwire.CatchupUnfollowRequest) (listenerwire.CatchupUnfollowAnswer, bool) {
	answer, owed := s.serveTopics(ctx, req, listenerwire.CatchupVerbUnfollow, listenerwire.CatchupContextUnfollow, request.RequestID, request.Change, nil, func(current []string) []string {
		return slices.DeleteFunc(slices.Sorted(slices.Values(current)), func(topic string) bool { return slices.Contains(request.Topics, topic) })
	})
	return listenerwire.CatchupUnfollowAnswer{RequestID: request.RequestID, Result: answer.Result, Refusal: answer.Refusal}, owed
}

// changeAnswer is the answer of a follow or an unfollow: its commit answer or its refusal.
type changeAnswer struct {
	Result  *native.ContextCommitAnswer
	Refusal *listenerwire.CatchupRefusal
}

// serveTopics answers a follow or an unfollow of the request subject's context, the change change of
// the attempt requestID: refused with its cause for a topic of followed the session may not follow,
// else the commit answer of the record changeTopics stores or finds.
func (s *Service) serveTopics(ctx context.Context, req *bus.ServiceRequest, verb listenerwire.CatchupVerb, kind listenerwire.CatchupContextRecordKind, requestID, change string, followed []string, apply func(current []string) []string) (changeAnswer, bool) {
	sid, cid, ok := sessionContext(req.Subject(), verb)
	if !ok {
		return changeAnswer{Refusal: badRequest()}, true
	}
	if req.Reply() == "" {
		return changeAnswer{}, false
	}
	if refusal := topicRefusal(sid, followed); refusal != nil {
		return changeAnswer{Refusal: refusal}, true
	}
	ctx, cancel := context.WithTimeout(ctx, contextOperationWait)
	defer cancel()
	commit, err := s.changeTopics(ctx, sid, cid, kind, change, apply)
	if err != nil {
		return changeAnswer{Refusal: s.operationRefusal(err, req.Subject(), requestID)}, true
	}
	return changeAnswer{Result: &commit}, true
}

// changeTopics stores the record of change, a follow or an unfollow of kind, of context cid of
// session sid, whose accepted set is apply of the record in force's, conditional on the context
// subject's last sequence, and answers its commit answer. The record repeats the rest of the
// context's whole accepted state from the record in force, the registration's pair, transfer and
// registration_stream among them. A retry of a change whose record the context holds is answered
// from that record and stores nothing (changeRecord). Otherwise a context not registered is refused
// unknown or retired, a set of more than listenerwire.CatchupTopicsMax topics too_many_topics, each
// with no write; and a change that leaves the set as it is stores nothing and answers the record in
// force. A write that loses to a newer record of the subject decides again on that record.
func (s *Service) changeTopics(ctx context.Context, sid, cid string, kind listenerwire.CatchupContextRecordKind, change string, apply func(current []string) []string) (native.ContextCommitAnswer, error) {
	subject, err := native.ContextSubject(sid, cid)
	if err != nil {
		return native.ContextCommitAnswer{}, err
	}
	for {
		state, err := s.recordInForce(ctx, subject, sid, cid)
		if err != nil {
			return native.ContextCommitAnswer{}, err
		}
		retried, found, err := s.changeRecord(ctx, subject, sid, cid, state, kind, change)
		switch {
		case err != nil:
			return native.ContextCommitAnswer{}, err
		case found:
			return retried.commit(change), nil
		}
		if err := state.refusal(); err != nil {
			return native.ContextCommitAnswer{}, err
		}
		topics := apply(state.record.Topics)
		if len(topics) > listenerwire.CatchupTopicsMax {
			return native.ContextCommitAnswer{}, refusedWith(listenerwire.CatchupRefusalTooManyTopics)
		}
		if slices.Equal(topics, slices.Sorted(slices.Values(state.record.Topics))) {
			return state.commit(change), nil
		}
		if commit, stored, err := s.writeNext(ctx, subject, state, kind, change, topics); err != nil || stored {
			return commit, err
		}
	}
}

// writeNext stores the record of change, of kind, that follows state's record in force with the
// accepted set topics (contextState.next), conditional on the subject's last sequence, and answers
// its commit answer. stored is false when a newer record of the subject came first.
func (s *Service) writeNext(ctx context.Context, subject string, state contextState, kind listenerwire.CatchupContextRecordKind, change string, topics []string) (native.ContextCommitAnswer, bool, error) {
	record := state.next(kind, change, topics)
	seq, stored, err := s.writeRecord(ctx, subject, record, "", state.last)
	if err != nil || !stored {
		return native.ContextCommitAnswer{}, false, err
	}
	return commitAnswer(change, seq, *record.RegistrationSeq, record), true, nil
}

// next is the record of kind, stored by the change change, that follows c's record in force with
// the accepted set topics: the rest of the context's state as the record in force holds it, under
// its registration in force.
func (c contextState) next(kind listenerwire.CatchupContextRecordKind, change string, topics []string) listenerwire.CatchupContextRecord {
	record := c.record
	registration := c.registrationSeq()
	record.Kind, record.Change, record.Topics, record.RegistrationSeq = kind, change, topics, &registration
	record.Term, record.NamedSeq = nil, nil
	return record
}

// serveRetire is the retire endpoint, envoy.catchup.v1.retire.session.<sid>.<ctx>: it retires the
// request subject's context alone, since the request names no other, and answers once its
// retirement record is stored (retire).
func (s *Service) serveRetire(ctx context.Context, req *bus.ServiceRequest, request listenerwire.CatchupRetireRequest) (listenerwire.CatchupRetireAnswer, bool) {
	refuse := func(refusal *listenerwire.CatchupRefusal) (listenerwire.CatchupRetireAnswer, bool) {
		return listenerwire.CatchupRetireAnswer{RequestID: request.RequestID, Refusal: refusal}, true
	}
	sid, cid, ok := sessionContext(req.Subject(), listenerwire.CatchupVerbRetire)
	if !ok {
		return refuse(badRequest())
	}
	if req.Reply() == "" {
		return listenerwire.CatchupRetireAnswer{}, false
	}
	ctx, cancel := context.WithTimeout(ctx, contextOperationWait)
	defer cancel()
	commit, err := s.retire(ctx, sid, cid, request.Change)
	if err != nil {
		return refuse(s.operationRefusal(err, req.Subject(), request.RequestID))
	}
	return listenerwire.CatchupRetireAnswer{RequestID: request.RequestID, Result: &commit}, true
}

// retire stores the retirement record of change, of context cid of session sid, the context's
// accepted state as its record in force holds it, conditional on the context subject's last
// sequence, and answers its commit answer. On the uncontended path that is one read of the
// subject's record in force and one publish; a retirement touches no subject the context follows
// and makes no consumer. A retry of a retirement whose record the context holds is answered from
// that record (changeRecord); a context whose record in force is another retirement is answered
// with that retirement's position, as a retry of a retirement already stored is; one whose subject
// holds no record in force is refused unknown. A write that loses to a newer record of the subject
// decides again on that record.
func (s *Service) retire(ctx context.Context, sid, cid, change string) (native.ContextCommitAnswer, error) {
	subject, err := native.ContextSubject(sid, cid)
	if err != nil {
		return native.ContextCommitAnswer{}, err
	}
	for {
		state, err := s.recordInForce(ctx, subject, sid, cid)
		if err != nil {
			return native.ContextCommitAnswer{}, err
		}
		retried, found, err := s.changeRecord(ctx, subject, sid, cid, state, listenerwire.CatchupContextRetirement, change)
		switch {
		case err != nil:
			return native.ContextCommitAnswer{}, err
		case found:
			return retried.commit(change), nil
		case !state.held:
			return native.ContextCommitAnswer{}, refusedWith(listenerwire.CatchupRefusalUnknown)
		case state.isRetired():
			return state.commit(change), nil
		}
		if commit, stored, err := s.writeNext(ctx, subject, state, listenerwire.CatchupContextRetirement, change, state.record.Topics); err != nil || stored {
			return commit, err
		}
	}
}
