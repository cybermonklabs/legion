package catchup

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/softlimit"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// A context's registration, follows, unfollows and retirement are changes, each committed by a
// conditional write of the context's head key in envoy_context_records (heads.go), whose record the
// bucket's source stores on the context's head subject of ENVOY_NOTIFICATIONS: that record's
// sequence is the change's cut. A change answers once its record has landed (landing.go). Each
// request names its change id, which every retry keeps: a retry finds the change in the head's
// newest change or among the head subject's records and is answered from it, so a change takes
// effect once. Each attempt of a change makes its calls on the replica's pinned connection that
// stands at the attempt's start (pinned), and the next attempt takes the one standing then. A write
// held across a drop then answers bus.ErrConnectionEnded and stores nothing: on a connection that
// reconnects in place it could land after a restore of the bucket, at a revision the restore reused.

const (
	// contextOperationWait bounds one context operation beside its landing waits, its reads, writes
	// and retries included: an operation not done by then is answered unavailable.
	contextOperationWait = 10 * time.Second
	// textRestoreAge is the age past which a change stores again each text or part it needs before
	// it commits, so a collector that judged the key unneeded from its age finds it young again.
	textRestoreAge = 24 * time.Hour
	// recordAttemptWait is how long one write of envoy_context_records, of a predecessor's progress
	// or of a dead-letter record waits for the stream's acknowledgement; a write not acknowledged by
	// then is resolved by reading its key or subject again, within what is left of the operation.
	recordAttemptWait = 3 * time.Second
)

// refusedError is an operation or a read the service refuses with refusal, which it answers in
// place of a result.
type refusedError struct {
	refusal *listenerwire.CatchupRefusal
}

func (e *refusedError) Error() string {
	return "catch-up refuses the request: " + string(e.refusal.Code)
}

// refusedWith is the refusedError of code, with the one-second retry where the code is a retry
// refusal.
func refusedWith(code listenerwire.CatchupRefusalCode) error {
	if code == listenerwire.CatchupRefusalUnavailable {
		return &refusedError{unavailableRefusal()}
	}
	return &refusedError{&listenerwire.CatchupRefusal{Code: code}}
}

// retired is the tail check's refusal of a context whose head in force is a retirement whose
// record landed at seq.
func retired(seq uint64) error {
	return &refusedError{&listenerwire.CatchupRefusal{Code: listenerwire.CatchupRefusalRetired, RetirementSeq: &seq}}
}

// operationWait is the bound of one context operation: contextOperationWait beside the two landing
// waits a change can make, of the head it read and of its own commit.
func (s *Service) operationWait() time.Duration {
	return contextOperationWait + 2*s.settings.LandingWait
}

// contextState is a context's head in force and, for a retirement, the position of the record at
// which it took effect.
type contextState struct {
	head          head
	retirementSeq uint64
}

// refusal is the refusal a tail check answers for a context with no registration in force: retired
// naming the retirement's record, or unknown for a head that carries lost, a creation record, no
// head key, or a retirement whose record the stream no longer holds. nil for a registered context.
func (c contextState) refusal() error {
	switch {
	case c.head.registered():
		return nil
	case c.head.retiredHead() && c.retirementSeq != 0:
		return retired(c.retirementSeq)
	}
	return refusedWith(listenerwire.CatchupRefusalUnknown)
}

// contextStateOf is the head in force of context cid of session sid: its head key's value once it
// has landed. A head that carries lost, a creation record and no value need no landing, since each
// answers unknown whatever has landed. A registration found unconfirmed is confirmed first, as every
// reader of its position does. A retirement whose record the stream no longer holds is collected
// first (collectContext), as R2 has the tail check run it, and the head is read again: once that
// collection has run, the same retirement names no position, and answers unknown.
func (s *Service) contextStateOf(ctx context.Context, sid, cid string) (contextState, error) {
	collected := ""
	for {
		h, err := s.readHead(ctx, s.store, sid, cid)
		if err != nil {
			return contextState{}, err
		}
		if h.value == nil || h.value.Lost != "" {
			return contextState{head: h}, nil
		}
		landed, err := s.awaitLanding(ctx, s.store, h)
		if err != nil {
			return contextState{}, err
		}
		if landed.stale {
			continue
		}
		if h.registered() && !h.confirmed() {
			if _, err := s.confirm(ctx, s.store, h, landed); err != nil && !errors.Is(err, errHeadMoved) {
				return contextState{}, err
			}
			continue
		}
		state := contextState{head: h}
		if h.retiredHead() && h.change() != collected {
			if state.retirementSeq, err = s.changePosition(ctx, s.store, h, landed); err != nil {
				return contextState{}, err
			}
			if state.retirementSeq == 0 {
				if err := s.collectContext(ctx, s.store, h, true); err != nil {
					return contextState{}, err
				}
				collected = h.change()
				continue
			}
		}
		return state, nil
	}
}

// changePosition is where h's newest change took effect on its head subject: the landing of h
// itself when h is that change's commit, else the change's first record, 0 when the stream holds
// none of it.
func (s *Service) changePosition(ctx context.Context, conn *bus.Client, h head, landed landing) (uint64, error) {
	if h.value.Collect == nil && landed.seq != 0 {
		return landed.seq, nil
	}
	_, subject, err := headSubjects(h.sid, h.cid)
	if err != nil {
		return 0, err
	}
	record, found, err := s.firstRecordOf(ctx, conn, subject, h.value.Change.ID, recordSearchStart(h))
	if err != nil || !found {
		return 0, err
	}
	return record.seq, nil
}

// operationRefusal is the refusal a context operation that failed with err answers: the refusal of
// a refusedError, or unavailable, logged, for an operation whose reads or writes failed, whose
// landing wait passed landing_wait, or that did not end within its bound.
func (s *Service) operationRefusal(err error, subject, requestID string) *listenerwire.CatchupRefusal {
	if refused := (*refusedError)(nil); errors.As(err, &refused) {
		return refused.refusal
	}
	s.logger.Warn("catch-up answered a context operation unavailable: its reads or writes failed", "subject", subject, "request_id", requestID, "error", err)
	return unavailableRefusal()
}

// topicRefusal is the refusal of the first of topics that session sid may not follow, naming it:
// restricted_lane for a lane the native path keeps from every session (restrictedLane), and
// private_subject for another session's private subject or a wildcard that reaches one
// (bus.ReachesPrivateStreamSubject, read with no roles, since the service holds none of the
// session's). nil when every topic may be followed.
func topicRefusal(sid string, topics []string) error {
	for _, topic := range topics {
		switch {
		case restrictedLane(topic):
			return &contextServiceError{word: "restricted_lane"}
		case bus.ReachesPrivateStreamSubject(sid, topic, nil):
			return &contextServiceError{word: "private_subject"}
		}
	}
	return nil
}

// commitAnswer is the commit answer of change, whose record landed at seq, under the confirmed
// registration reg: its position, registration_stream and watermark are the descriptor's, never the
// stream's identity now, so every replica and every retry answers the same.
func commitAnswer(change string, seq uint64, reg listenerwire.CatchupHeadRegistration) (native.ContextCommitAnswer, error) {
	if reg.Seq == nil {
		return native.ContextCommitAnswer{}, fmt.Errorf("the change %s names the registration %s, which no confirmation positions", change, reg.ID)
	}
	return native.ContextCommitAnswer{
		Change:             change,
		Seq:                seq,
		RegistrationSeq:    *reg.Seq,
		RegistrationStream: reg.Stream,
		Watermark:          native.ContextWatermark{Seq: reg.Watermark.Seq, At: reg.Watermark.At},
	}, nil
}

// ensureKey stores value under key, a topic text, authority part or staged part of context cid of
// session sid, while the key holds no value, and stores a value older than textRestoreAge again
// with its own bytes, each by the fenced store (storeFenced). A key that holds a value is not
// written over: a text proves itself by its key's digest, and an authority part was stored only
// with bytes that hash to the context.
func (s *Service) ensureKey(ctx context.Context, conn *bus.Client, sid, cid, key string, value []byte) error {
	return s.storeFenced(ctx, conn, sid, cid, key, value, textRestoreAge)
}

// storeTexts stores the text of each of topics of context cid of session sid (ensureKey).
func (s *Service) storeTexts(ctx context.Context, conn *bus.Client, sid, cid string, topics []string) error {
	for _, topic := range topics {
		text, err := listenerwire.EncodeCatchupTopicText(topic)
		if err != nil {
			return err
		}
		digest, err := native.TopicDigest(topic)
		if err != nil {
			return err
		}
		key, err := native.ContextTopicKey(sid, cid, digest)
		if err != nil {
			return err
		}
		if err := s.ensureKey(ctx, conn, sid, cid, key, text); err != nil {
			return err
		}
	}
	return nil
}

// refreshTexts stores again, with its own bytes, the text of each topic of digests that context cid
// of session sid holds older than textRestoreAge, and stores no text it does not hold (storeFenced).
// A change refreshes each text it touches before it commits, a topic it stops following included:
// the collector keeps a text a commit of the last 72 hours touched, and judges it by its age.
func (s *Service) refreshTexts(ctx context.Context, conn *bus.Client, sid, cid string, digests []string) error {
	for _, digest := range digests {
		key, err := native.ContextTopicKey(sid, cid, digest)
		if err != nil {
			return err
		}
		if err := s.storeFenced(ctx, conn, sid, cid, key, nil, textRestoreAge); err != nil {
			return err
		}
	}
	return nil
}

// storeAuthority stores each authority part of context cid of session sid of scope, readOnly and
// projects (ensureKey), which hash to cid since the endpoint checked them, and answers their number.
func (s *Service) storeAuthority(ctx context.Context, conn *bus.Client, sid, cid, scope string, readOnly bool, projects []string) (uint64, error) {
	parts, err := listenerwire.EncodeCatchupAuthorityParts(sid, scope, readOnly, projects)
	if err != nil {
		return 0, err
	}
	for n, part := range parts {
		key, err := native.ContextAuthorityKey(sid, cid, uint64(n))
		if err != nil {
			return 0, err
		}
		if err := s.ensureKey(ctx, conn, sid, cid, key, part); err != nil {
			return 0, err
		}
	}
	return uint64(len(parts)), nil
}

// register admits context cid of session sid. It reads the session's verified transition history
// (readProfile) and captures the pair the registration keeps, the mailbox stream's identity and
// tail and the service's time read just before them (captureTail), before its commit.
//
// Then, on the head as it stands: a key with no value first takes the creation record, conditional
// on its delete marker's revision or 0, so the commit is conditional on a nonzero revision; every
// other value is waited for until it has landed. A registration whose change id the head or its
// records hold is answered from that registration. A registered head of the same accepted set is
// answered with its registration in force and stores nothing, and an unconfirmed one is confirmed
// first. Otherwise the session's transfer gate (admitTransfer) and step 1, the topic texts, the
// texts of the topics it stops following stored again where they are old (refreshTexts), and the
// authority parts, come before the bucket stream's last sequence G is read; a key store that finds
// the head key deleted starts again from the creation record. Then the count of the session's
// other registered contexts is read up to G, and a new slot at Settings.ContextCap is
// refused too_many_contexts. The commit is one append conditional on G and on the head's revision,
// so a write of any head of the session after the count refuses it and the registration decides
// again on a fresh count: two registrations racing for the last slot, on one replica or two, cannot
// both take it. It answers once its record has landed and its confirmation names that position.
// Each turn of its loop is an attempt on the pinned connection standing at the turn's start, the
// first turn on the one the capture read; a commit whose connection has ended answers unavailable,
// and one whose answer was lost is read back by the next turn.
func (s *Service) register(ctx context.Context, sid, cid string, request listenerwire.CatchupRegisterRequest) (listenerwire.CatchupRegisterResult, error) {
	gate, err := s.readProfile(ctx, sid)
	if err != nil {
		return listenerwire.CatchupRegisterResult{}, err
	}
	conn, err := s.pinned()
	if err != nil {
		return listenerwire.CatchupRegisterResult{}, err
	}
	pair, err := s.captureTail(ctx, conn)
	if err != nil {
		return listenerwire.CatchupRegisterResult{}, err
	}
	key, subject, err := headSubjects(sid, cid)
	if err != nil {
		return listenerwire.CatchupRegisterResult{}, err
	}
	for turn := 0; ; turn++ {
		if turn > 0 {
			if conn, err = s.pinned(); err != nil {
				return listenerwire.CatchupRegisterResult{}, err
			}
		}
		h, err := s.readHead(ctx, conn, sid, cid)
		if err != nil {
			return listenerwire.CatchupRegisterResult{}, err
		}
		if h.value == nil && h.creation == nil {
			if gate.moved {
				if _, err := s.admitTransfer(ctx, conn, sid, gate.transferID); err != nil {
					return listenerwire.CatchupRegisterResult{}, err
				}
			}
			if err := s.createHead(ctx, conn, h); err != nil && !errors.Is(err, errHeadMoved) {
				return listenerwire.CatchupRegisterResult{}, err
			}
			continue
		}
		landed, err := s.awaitLanding(ctx, conn, h)
		if err != nil {
			return listenerwire.CatchupRegisterResult{}, err
		}
		if landed.stale {
			continue
		}
		if h.value != nil && h.value.Registration.Seq == nil && h.value.Lost == "" {
			if _, err := s.confirm(ctx, conn, h, landed); err != nil && !errors.Is(err, errHeadMoved) {
				return listenerwire.CatchupRegisterResult{}, err
			}
			continue
		}
		reg, found, err := s.registrationOfChange(ctx, conn, h, subject, request.Change)
		if err != nil {
			return listenerwire.CatchupRegisterResult{}, err
		}
		if found {
			// This request finds its own commit here when another reader confirmed it first or its
			// acknowledgement was lost. The pair it captured marks the commit as its own; only a
			// pair another request saved takes the saved watermark's identity test.
			own := reg.Watermark.Seq == pair.tail && reg.Watermark.At.Equal(pair.at)
			return s.registrationResult(ctx, conn, sid, request.Change, reg, pair, own)
		}
		var activated *activation
		if gate.moved {
			if activated, err = s.admitTransfer(ctx, conn, sid, gate.transferID); err != nil {
				return listenerwire.CatchupRegisterResult{}, err
			}
		}
		topics := slices.Compact(slices.Sorted(slices.Values(request.Topics)))
		if activated != nil {
			topics = activated.followed
		}
		accepted, err := topicDigests(topics)
		if err != nil {
			return listenerwire.CatchupRegisterResult{}, err
		}
		if h.registered() && activated == nil && slices.Equal(h.value.Registration.Accepted, accepted) {
			return s.registrationResult(ctx, conn, sid, request.Change, h.value.Registration, pair, false)
		}
		err = s.storeTexts(ctx, conn, sid, cid, topics)
		if err == nil && h.value != nil {
			err = s.refreshTexts(ctx, conn, sid, cid, slices.DeleteFunc(slices.Clone(h.value.Follows), func(digest string) bool {
				return slices.Contains(accepted, digest)
			}))
		}
		var parts uint64
		if err == nil {
			parts, err = s.storeAuthority(ctx, conn, sid, cid, request.Scope, request.ReadOnly, request.Projects)
		}
		if errors.Is(err, errNoLiveHead) {
			continue
		}
		if err != nil {
			return listenerwire.CatchupRegisterResult{}, err
		}
		proof, err := s.prepareAcceptedHeads(ctx, conn, sid, cid)
		if err != nil {
			if errors.Is(err, errHeadMoved) {
				continue
			}
			return listenerwire.CatchupRegisterResult{}, err
		}
		g, origin, err := s.bucketGeneration(ctx, conn)
		if err != nil {
			return listenerwire.CatchupRegisterResult{}, err
		}
		if !h.registered() {
			others, err := s.countPreparedHeads(ctx, conn, sid, cid, g, proof)
			if errors.Is(err, errHeadMoved) {
				continue
			}
			if err != nil {
				return listenerwire.CatchupRegisterResult{}, err
			}
			if others >= s.settings.ContextCap {
				return listenerwire.CatchupRegisterResult{}, contextRule(native.ContextRefusalTooManyContexts)
			}
		}
		value := registrationHead(h, request.Change, origin, accepted, parts, pair, activated)
		s.hooks.recordWrites(ctx, subject)
		revision, err := s.appendRegistration(ctx, conn, h, value, g)
		if errors.Is(err, errHeadMoved) {
			continue
		}
		if err != nil {
			var refused *refusedError
			if errors.As(err, &refused) || errors.Is(err, bus.ErrConnectionEnded) {
				return listenerwire.CatchupRegisterResult{}, err
			}
			s.logger.Info("catch-up reads back a registration whose commit it could not confirm", "key", key, "change", request.Change, "error", err)
			continue
		}
		committed := h
		committed.revision, committed.value, committed.creation, committed.marker = revision, &value, nil, false
		landed, err = s.awaitLanding(ctx, conn, committed)
		if err != nil {
			return listenerwire.CatchupRegisterResult{}, err
		}
		if landed.stale {
			continue
		}
		confirmed, err := s.confirm(ctx, conn, committed, landed)
		if errors.Is(err, errHeadMoved) {
			continue
		}
		if err != nil {
			return listenerwire.CatchupRegisterResult{}, err
		}
		return s.registrationResult(ctx, conn, sid, request.Change, confirmed.value.Registration, pair, true)
	}
}

// createHead stores the creation record in h's key, which holds no value, conditional on its delete
// marker's revision or on 0: an ordinary write, admitted at its record's stored size. A count of the
// session's registered contexts at the cap first refuses the registration, so a registration that
// cannot take a slot writes nothing. A write that came first, or one whose acknowledgement does not
// come within recordAttemptWait, is errHeadMoved: the caller reads the key again.
func (s *Service) createHead(ctx context.Context, conn *bus.Client, h head) error {
	others, err := s.registeredElsewhere(ctx, conn, h.sid, h.cid, math.MaxUint64)
	if err != nil {
		return err
	}
	if others >= s.settings.ContextCap {
		return contextRule(native.ContextRefusalTooManyContexts)
	}
	body, err := listenerwire.EncodeCatchup(listenerwire.CatchupContextCreation{Create: true})
	if err != nil {
		return err
	}
	key, err := native.ContextHeadKey(h.sid, h.cid)
	if err != nil {
		return err
	}
	charge, err := headCharge(h.sid, h.cid, h.revision+1, body)
	if err != nil {
		return err
	}
	write, err := s.admit(ctx, softlimit.Ordinary, charge)
	if err != nil {
		return err
	}
	attempt, cancel := context.WithTimeout(ctx, recordAttemptWait)
	revision, err := conn.UpdateKey(attempt, native.ContextRecordsBucket, key, body, h.revision)
	cancel()
	s.settleOrdinary(write, err, ordinaryWrite{key: key, after: h.revision, conditional: true, body: body}, revision)
	if errors.Is(err, bus.ErrWrongLastSequence) || errors.Is(err, bus.ErrUnacknowledged) {
		return errHeadMoved
	}
	if err != nil {
		return fmt.Errorf("store the creation record of %s: %w", key, err)
	}
	return nil
}

// registeredElsewhere counts the registered contexts of session sid other than cid whose head keys
// are stored at or below last: admission's count, read from each head key's value.
func (s *Service) registeredElsewhere(ctx context.Context, conn *bus.Client, sid, cid string, _ uint64) (int, error) {
	for {
		heads, err := s.prepareAcceptedHeads(ctx, conn, sid, cid)
		if errors.Is(err, errHeadMoved) {
			continue
		}
		return len(heads), err
	}
}

// prepareAcceptedHeads is the registered heads of session sid's contexts other than cid, each landed
// and confirmed, the proof admission's count is checked against after G. It makes every write the
// count needs first: a confirmation, and the collection of a retired context whose retirement's
// record the stream no longer holds (collectContext), as R2 has admission's count run it; a write
// that changed a head is errHeadMoved, and the caller reads the heads again.
func (s *Service) prepareAcceptedHeads(ctx context.Context, conn *bus.Client, sid, cid string) ([]head, error) {
	heads, err := s.sessionHeads(ctx, conn, sid, math.MaxUint64)
	if err != nil {
		return nil, err
	}
	proof := heads[:0]
	for _, h := range heads {
		if h.cid == cid || h.value == nil || h.value.Lost != "" {
			continue
		}
		landed, err := s.awaitLanding(ctx, conn, h)
		if err != nil {
			return nil, err
		}
		if landed.stale {
			return nil, errHeadMoved
		}
		if h.registered() && !h.confirmed() {
			if _, err := s.confirm(ctx, conn, h, landed); err != nil && !errors.Is(err, errHeadMoved) {
				return nil, err
			}
			return nil, errHeadMoved
		}
		if h.retiredHead() {
			seq, err := s.changePosition(ctx, conn, h, landed)
			if err != nil {
				return nil, err
			}
			if seq != 0 {
				continue
			}
			if err := s.collectContext(ctx, conn, h, true); err != nil {
				return nil, err
			}
			after, err := s.readHead(ctx, conn, sid, h.cid)
			if err != nil {
				return nil, err
			}
			if after.revision != h.revision {
				return nil, errHeadMoved
			}
			continue
		}
		if h.registered() {
			proof = append(proof, h)
		}
	}
	return proof, nil
}

// A helper write invalidates G. Preparation must finish before it is read.
func (s *Service) countPreparedHeads(ctx context.Context, conn *bus.Client, sid, cid string, g uint64, proof []head) (int, error) {
	heads, err := s.sessionHeads(ctx, conn, sid, g)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, h := range heads {
		if h.cid == cid || !h.registered() {
			continue
		}
		if !slices.ContainsFunc(proof, func(proved head) bool {
			return proved.cid == h.cid && proved.revision == h.revision
		}) {
			return 0, errHeadMoved
		}
		n++
	}
	return n, nil
}

// registrationHead is the commit of the registration change of h's context accepting the topics
// whose digests are accepted, with parts authority parts and the pair it captured: registered, with
// no position yet, following its accepted set, touching each topic of that set and each the context
// followed before that the set leaves out, and with no lost member. Both its identities name the
// new commit, under origin, the bucket's logical generation, and no witness.
func registrationHead(h head, change, origin string, accepted []string, parts uint64, pair capture, activated *activation) listenerwire.CatchupContextHead {
	before := []string{}
	statusBefore := listenerwire.CatchupStatusUnknown
	if h.value != nil {
		before, statusBefore = h.value.Follows, h.value.Status
	}
	named := slices.Clone(accepted)
	for _, digest := range before {
		if !slices.Contains(accepted, digest) {
			named = append(named, digest)
		}
	}
	slices.Sort(named)
	identity := listenerwire.CatchupHeadIdentity{Origin: origin}
	value := listenerwire.CatchupContextHead{
		Status:       listenerwire.CatchupStatusRegistered,
		StatusBefore: statusBefore,
		Registration: listenerwire.CatchupHeadRegistration{
			ID:        change,
			Identity:  identity,
			Accepted:  accepted,
			Watermark: listenerwire.CatchupHeadWatermark{MailboxStreamID: pair.identity, Seq: pair.tail, At: pair.at},
		},
		Follows: accepted,
		Change:  listenerwire.CatchupHeadChange{ID: change, Identity: identity, Kind: listenerwire.CatchupChangeRegistration, Topics: touches(before, accepted, named)},
		Parts:   parts,
	}
	if activated != nil {
		transfer := activated.transfer
		value.Registration.Transfer = &transfer
	}
	return value
}

// appendRegistration appends value, a registration's commit, to h's key, conditional on h's
// revision and on G, the bucket stream's last sequence read before the count. Its one admission is
// the stored size of the commit and of one confirmation, which then lands as a settling write.
func (s *Service) appendRegistration(ctx context.Context, conn *bus.Client, h head, value listenerwire.CatchupContextHead, g uint64) (uint64, error) {
	confirmed := value
	status, err := conn.StreamStatus(ctx, bus.Stream, "")
	if err != nil {
		return 0, fmt.Errorf("read the state of %s: %w", bus.Stream, err)
	}
	stream, err := native.RegistrationStream(status.ID)
	if err != nil {
		return 0, fmt.Errorf("the registration_stream of %s's identity: %w", bus.Stream, err)
	}
	seq := status.LastSequence + 1
	confirmed.Registration.Seq, confirmed.Registration.Stream = &seq, stream
	body, err := listenerwire.EncodeCatchup(confirmed)
	if err != nil {
		return 0, err
	}
	reserve, err := headCharge(h.sid, h.cid, g+2, body)
	if err != nil {
		return 0, err
	}
	return s.writeHead(ctx, conn, h, value, softlimit.Ordinary, &g, reserve)
}

// registrationOfChange is the registration change committed on h's context, and whether one did:
// the registration in force when its id is change, read from the head's descriptor whatever its
// records have left; else the first record of change on the head subject with the position its
// confirmation names, which a later registration replaced since.
func (s *Service) registrationOfChange(ctx context.Context, conn *bus.Client, h head, subject, change string) (listenerwire.CatchupHeadRegistration, bool, error) {
	if h.value != nil && h.value.Registration.ID == change && h.value.Registration.Seq != nil {
		return h.value.Registration, true, nil
	}
	record, found, err := s.firstRecordOf(ctx, conn, subject, change, 1)
	if err != nil || !found || record.value.Change.Kind != listenerwire.CatchupChangeRegistration {
		return listenerwire.CatchupHeadRegistration{}, false, err
	}
	for from := record.seq; ; {
		confirmation, found, err := s.firstRecordOf(ctx, conn, subject, change, from)
		if err != nil {
			return listenerwire.CatchupHeadRegistration{}, false, err
		}
		if !found {
			return listenerwire.CatchupHeadRegistration{}, false, fmt.Errorf("the registration %s on %s holds no confirmation the stream still holds", change, subject)
		}
		if confirmation.value.Registration.Seq != nil {
			return confirmation.value.Registration, true, nil
		}
		from = confirmation.seq + 1
	}
}

// registrationResult is the answer of the registration change under the registration reg: its
// commit answer, whose seq and registration_seq are both the registration's position, the transfer
// it activated, and the first watermark under the mailbox identity the pair counts in
// (savedWatermarkIdentity). fresh says the request captured reg's pair itself.
func (s *Service) registrationResult(ctx context.Context, conn *bus.Client, sid, change string, reg listenerwire.CatchupHeadRegistration, taken capture, fresh bool) (listenerwire.CatchupRegisterResult, error) {
	commit, err := commitAnswer(change, 0, reg)
	if err != nil {
		return listenerwire.CatchupRegisterResult{}, err
	}
	commit.Seq = commit.RegistrationSeq
	identity, err := s.savedWatermarkIdentity(ctx, conn, sid, reg, taken, fresh)
	if err != nil {
		return listenerwire.CatchupRegisterResult{}, err
	}
	accountedSeq, accountedAt, err := s.firstWatermark(ctx, conn, sid, reg, identity)
	if err != nil {
		return listenerwire.CatchupRegisterResult{}, err
	}
	return listenerwire.CatchupRegisterResult{
		Commit:          commit,
		MailboxStreamID: identity,
		AccountedSeq:    accountedSeq,
		AccountedAt:     accountedAt,
		Transfer:        reg.Transfer,
	}, nil
}

// savedWatermarkIdentity is the ENVOY_MAILBOXES identity reg's watermark pair counts in, the one
// read of a saved watermark's identity: the identity this request captured the pair under, where it
// did (fresh). It reads no identity from reg's watermark, so a saved pair counts in the stream's
// identity now only where that identity already held when the pair was captured: the stream holds
// no recovery record, and it was created more than the clock-skew bound before the pair's time, as
// a stream recreated with no restore changes its identity and writes none. Any other saved pair is
// refused unavailable, since naming the identity now would be a guess.
func (s *Service) savedWatermarkIdentity(ctx context.Context, conn *bus.Client, sid string, reg listenerwire.CatchupHeadRegistration, taken capture, fresh bool) (string, error) {
	if fresh {
		return taken.identity, nil
	}
	status, err := conn.StreamStatus(ctx, native.MailboxStream, "")
	if err != nil {
		return "", fmt.Errorf("read the state of %s: %w", native.MailboxStream, err)
	}
	chain, err := listenerwire.DecodeRecoveryChain(native.MailboxStream, status.ID, status.Metadata)
	if err != nil {
		return "", fmt.Errorf("read the recovery records of %s: %w", native.MailboxStream, err)
	}
	restores := chain.Links()
	if len(restores) == 0 && status.Created.Before(reg.Watermark.At.Add(-s.settings.ClockSkew)) {
		return status.ID, nil
	}
	s.logger.Warn("catch-up answers a registration unavailable: its saved watermark names no mailbox identity, and the mailbox stream's identity now may not be the one it was captured under",
		"session", sid, "registration", reg.ID, "watermark_seq", reg.Watermark.Seq, "watermark_at", reg.Watermark.At,
		"restores", len(restores), "stream_created", status.Created)
	return "", refusedWith(listenerwire.CatchupRefusalUnavailable)
}

// firstWatermark is a registration's first watermark: the lowest accounted_seq and the oldest
// accounted_at over reg's pair and the watermark of each context of session sid whose head subject
// held a head before reg's position, the context's own earlier registration included, read from
// each one's position key, each under identity. When one of them has none under identity, the first
// watermark is accounted_seq 0 with no accounted_at, which the first read takes as expired. So is an
// activation's under floor_unknown, whose start is a retained start that mail before it may have
// expired from, so its first read reports one retention gap before its first copy.
func (s *Service) firstWatermark(ctx context.Context, conn *bus.Client, sid string, reg listenerwire.CatchupHeadRegistration, identity string) (uint64, time.Time, error) {
	if reg.Transfer != nil && reg.Transfer.FloorUnknown {
		return 0, time.Time{}, nil
	}
	heads, err := s.sessionHeads(ctx, conn, sid, math.MaxUint64)
	if err != nil {
		return 0, time.Time{}, err
	}
	seq, at := reg.Watermark.Seq, reg.Watermark.At
	for _, h := range heads {
		earlier, err := s.headBefore(ctx, conn, h, *reg.Seq)
		if err != nil {
			return 0, time.Time{}, err
		}
		if !earlier {
			continue
		}
		position, held, err := s.position(ctx, conn, sid, h.cid)
		if err != nil {
			return 0, time.Time{}, fmt.Errorf("read the position of context %s: %w", h.cid, err)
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

// headBefore reports whether h's head subject holds a head record, no creation record or marker,
// stored before seq.
func (s *Service) headBefore(ctx context.Context, conn *bus.Client, h head, seq uint64) (bool, error) {
	_, subject, err := headSubjects(h.sid, h.cid)
	if err != nil {
		return false, err
	}
	for from := uint64(1); from < seq; {
		record, found, err := s.nextRecord(ctx, conn, subject, from)
		if err != nil || !found || record.seq >= seq {
			return false, err
		}
		if record.value != nil {
			return true, nil
		}
		from = record.seq + 1
	}
	return false, nil
}

// changeTopics commits change, a follow or an unfollow of topics by context cid of session sid,
// and answers its commit answer. The first read of the head comes before step 1, so a change of a
// context with no registration stores nothing (unregistered). A follow then stores each topic's
// text (step 1). Step 2 waits for the head's landing, answers a change it finds committed
// (committedChange), confirms an unconfirmed registration, stores again each text the change
// touches whose key is older than textRestoreAge (storeTexts, refreshTexts), and writes the commit
// on the head's revision: the head in force with the follows after the change, each touched topic
// with whether the context follows it after and followed it just before, past
// listenerwire.CatchupTopicsMax refused too_many_topics with no write. A commit another write came
// before decides again. The first read and step 1 are one attempt, and each turn of step 2 another,
// each on the pinned connection standing at its start.
func (s *Service) changeTopics(ctx context.Context, sid, cid string, kind listenerwire.CatchupContextChangeKind, change string, topics []string) (native.ContextCommitAnswer, error) {
	digests, err := topicDigests(topics)
	if err != nil {
		return native.ContextCommitAnswer{}, err
	}
	conn, err := s.pinned()
	if err != nil {
		return native.ContextCommitAnswer{}, err
	}
	h, err := s.readHead(ctx, conn, sid, cid)
	if err != nil {
		return native.ContextCommitAnswer{}, err
	}
	if !h.registered() {
		return s.unregistered(ctx, conn, h, change, false)
	}
	if kind == listenerwire.CatchupChangeFollow {
		if err := s.storeTexts(ctx, conn, sid, cid, topics); err != nil {
			return native.ContextCommitAnswer{}, err
		}
	}
	for {
		conn, err := s.pinned()
		if err != nil {
			return native.ContextCommitAnswer{}, err
		}
		h, err := s.readHead(ctx, conn, sid, cid)
		if err != nil {
			return native.ContextCommitAnswer{}, err
		}
		if !h.registered() {
			return s.unregistered(ctx, conn, h, change, false)
		}
		landed, err := s.awaitLanding(ctx, conn, h)
		if err != nil {
			return native.ContextCommitAnswer{}, err
		}
		if landed.stale {
			continue
		}
		if commit, found, err := s.committedChange(ctx, conn, h, landed, change); err != nil || found {
			return commit, err
		}
		if !h.confirmed() {
			if _, err := s.confirm(ctx, conn, h, landed); err != nil && !errors.Is(err, errHeadMoved) {
				return native.ContextCommitAnswer{}, err
			}
			continue
		}
		if kind == listenerwire.CatchupChangeFollow {
			err = s.storeTexts(ctx, conn, sid, cid, topics)
		} else {
			err = s.refreshTexts(ctx, conn, sid, cid, digests)
		}
		if err != nil {
			return native.ContextCommitAnswer{}, err
		}
		before := h.value.Follows
		var after []string
		if kind == listenerwire.CatchupChangeFollow {
			after = slices.Compact(slices.Sorted(slices.Values(append(slices.Clone(before), digests...))))
		} else {
			after = slices.DeleteFunc(slices.Clone(before), func(digest string) bool { return slices.Contains(digests, digest) })
		}
		if len(after) > listenerwire.CatchupTopicsMax {
			return native.ContextCommitAnswer{}, contextRule(native.ContextRefusalTooManyTopics)
		}
		value := *h.value
		value.StatusBefore, value.Follows = value.Status, after
		value.Change = listenerwire.CatchupHeadChange{ID: change, Identity: listenerwire.CatchupHeadIdentity{Origin: landed.origin}, Kind: kind, Topics: touches(before, after, digests)}
		value.Retirement, value.Collect = nil, nil
		if commit, done, err := s.commitChange(ctx, conn, h, value, softlimit.Ordinary); err != nil || done {
			return commit, err
		}
	}
}

// commitChange writes value, the commit of a change on h, as class, on conn, the attempt's pinned
// connection, and answers its commit answer once its record has landed. done is false when the
// caller decides again: another write came first, the write's answer was lost, or a later value
// landed over it, in each of which the next step 2 finds the change where it committed. A write
// whose connection has ended sent nothing, and ends the attempt with its error.
func (s *Service) commitChange(ctx context.Context, conn *bus.Client, h head, value listenerwire.CatchupContextHead, class softlimit.Class) (native.ContextCommitAnswer, bool, error) {
	_, subject, err := headSubjects(h.sid, h.cid)
	if err != nil {
		return native.ContextCommitAnswer{}, false, err
	}
	s.hooks.recordWrites(ctx, subject)
	revision, err := s.writeHead(ctx, conn, h, value, class, nil, 0)
	if errors.Is(err, errHeadMoved) {
		return native.ContextCommitAnswer{}, false, nil
	}
	if err != nil {
		var refused *refusedError
		if errors.As(err, &refused) || errors.Is(err, bus.ErrConnectionEnded) {
			return native.ContextCommitAnswer{}, false, err
		}
		s.logger.Info("catch-up reads back a change whose commit it could not confirm", "subject", subject, "change", value.Change.ID, "error", err)
		return native.ContextCommitAnswer{}, false, nil
	}
	committed := h
	committed.revision, committed.value = revision, &value
	landed, err := s.awaitLanding(ctx, conn, committed)
	if err != nil || landed.stale || landed.seq == 0 {
		return native.ContextCommitAnswer{}, false, err
	}
	commit, err := commitAnswer(value.Change.ID, landed.seq, value.Registration)
	return commit, err == nil, err
}

// committedChange is the commit answer of change when h's context committed it: at h's own landing
// when h is that change's commit, else at the first record of change from the registration in force
// on. A change whose records the stream no longer holds is found nowhere, and is applied again
// against the head in force.
func (s *Service) committedChange(ctx context.Context, conn *bus.Client, h head, landed landing, change string) (native.ContextCommitAnswer, bool, error) {
	if h.change() == change && h.value.Collect == nil && landed.seq != 0 {
		commit, err := commitAnswer(change, landed.seq, h.value.Registration)
		return commit, err == nil, err
	}
	_, subject, err := headSubjects(h.sid, h.cid)
	if err != nil {
		return native.ContextCommitAnswer{}, false, err
	}
	record, found, err := s.firstRecordOf(ctx, conn, subject, change, 1)
	if err != nil || !found {
		return native.ContextCommitAnswer{}, false, err
	}
	commit, err := commitAnswer(change, record.seq, record.value.Registration)
	return commit, err == nil, err
}

// unregistered decides a change of h's context, whose head holds no registration in force, with no
// write and no sync: a change found among the head subject's records has landed and is answered at
// once; one found only in h's newest change has committed and is answered once h has landed. A
// session's own retirement (retirement) that meets a retirement with no lost member is answered
// that retirement's commit answer once it has landed. Every other change is refused, unknown or
// retired (head.unregisteredRefusal), naming no position.
func (s *Service) unregistered(ctx context.Context, conn *bus.Client, h head, change string, retirement bool) (native.ContextCommitAnswer, error) {
	_, subject, err := headSubjects(h.sid, h.cid)
	if err != nil {
		return native.ContextCommitAnswer{}, err
	}
	record, found, err := s.firstRecordOf(ctx, conn, subject, change, 1)
	if err != nil {
		return native.ContextCommitAnswer{}, err
	}
	if found {
		return commitAnswer(change, record.seq, record.value.Registration)
	}
	inForce := retirement && h.retiredHead()
	if h.change() != change && !inForce {
		return native.ContextCommitAnswer{}, h.unregisteredRefusal()
	}
	landed, err := s.awaitLanding(ctx, conn, h)
	if err != nil {
		return native.ContextCommitAnswer{}, err
	}
	if landed.stale {
		return native.ContextCommitAnswer{}, refusedWith(listenerwire.CatchupRefusalUnavailable)
	}
	position, err := s.changePosition(ctx, conn, h, landed)
	if err != nil {
		return native.ContextCommitAnswer{}, err
	}
	if position == 0 {
		return native.ContextCommitAnswer{}, h.unregisteredRefusal()
	}
	return commitAnswer(change, position, h.value.Registration)
}

// retire commits change, the session's own retirement of context cid of session sid, and answers
// its commit answer. It stores nothing in step 1 and decides at step 2's read, so its uncontended
// path is one read of the head key and one conditional write of its commit, beside the waits for
// the landing of the head it read and of its own record; it touches no subject the context follows
// and makes no consumer. A head with no registration in force is decided as unregistered decides
// a session's own retirement. The commit is a settling write from the reserve. Each turn of its
// loop is an attempt on the pinned connection standing at the turn's start.
func (s *Service) retire(ctx context.Context, sid, cid, change string) (native.ContextCommitAnswer, error) {
	for {
		conn, err := s.pinned()
		if err != nil {
			return native.ContextCommitAnswer{}, err
		}
		h, err := s.readHead(ctx, conn, sid, cid)
		if err != nil {
			return native.ContextCommitAnswer{}, err
		}
		if !h.registered() {
			return s.unregistered(ctx, conn, h, change, true)
		}
		landed, err := s.awaitLanding(ctx, conn, h)
		if err != nil {
			return native.ContextCommitAnswer{}, err
		}
		if landed.stale {
			continue
		}
		if commit, found, err := s.committedChange(ctx, conn, h, landed, change); err != nil || found {
			return commit, err
		}
		if !h.confirmed() {
			if _, err := s.confirm(ctx, conn, h, landed); err != nil && !errors.Is(err, errHeadMoved) {
				return native.ContextCommitAnswer{}, err
			}
			continue
		}
		value := *h.value
		value.Status, value.StatusBefore = listenerwire.CatchupStatusRetired, value.Status
		value.Change = listenerwire.CatchupHeadChange{ID: change, Identity: listenerwire.CatchupHeadIdentity{Origin: landed.origin}, Kind: listenerwire.CatchupChangeRetirement, Topics: []listenerwire.CatchupHeadTouch{}}
		value.Retirement, value.Collect = nil, nil
		if commit, done, err := s.commitChange(ctx, conn, h, value, softlimit.Settling); err != nil || done {
			return commit, err
		}
	}
}
