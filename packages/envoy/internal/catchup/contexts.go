package catchup

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contextstate"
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
	// textRestoreAge is the age past which step 2 of a change stores again each text, index key or
	// part it relies on before it commits, so a collector that judged the key unneeded from its age
	// finds it young again.
	textRestoreAge = 24 * time.Hour
	// recordAttemptWait is how long one write of envoy_context_records, of a predecessor's progress
	// or of a dead-letter record waits for the stream's acknowledgement; a write not acknowledged by
	// then is resolved by reading its key or subject again, within what is left of the operation.
	recordAttemptWait = 3 * time.Second
)

func (h hooks) recordAttemptWait() time.Duration {
	return cmp.Or(h.recordWait, recordAttemptWait)
}

func (h hooks) textRestoreAge() time.Duration {
	return cmp.Or(h.textRestore, textRestoreAge)
}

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

// retired is a read's refusal of a context whose head in force is a retirement whose record landed
// at seq.
func retired(seq uint64) error {
	return &refusedError{&listenerwire.CatchupRefusal{Code: listenerwire.CatchupRefusalRetired, RetirementSeq: &seq}}
}

const UnavailableAnswersSeries = "envoy_catchup_unavailable_answers_total"

type unavailableError struct {
	reason string
	retry  time.Duration
}

func (e *unavailableError) Error() string {
	return "catch-up unavailable: " + e.reason
}

func unavailableFor(err error) *listenerwire.CatchupRefusal {
	refusal := unavailableRefusal()
	var unavailable *unavailableError
	if errors.As(err, &unavailable) {
		retry := unavailable.retry / time.Millisecond
		if unavailable.retry%time.Millisecond != 0 {
			retry++
		}
		*refusal.RetryAfterMs = uint64(retry)
	}
	return refusal
}

func (s *Service) countUnavailableAnswer(err error) {
	var unavailable *unavailableError
	if errors.As(err, &unavailable) && unavailable.reason != "" {
		s.unavailableAnswers.Inc([2]string{"reason", unavailable.reason})
	}
}

func (s *Service) unavailableAnswer(err error) *listenerwire.CatchupRefusal {
	s.countUnavailableAnswer(err)
	return unavailableFor(err)
}

// operationWait is the bound of one context operation under the replica's landing_wait
// (operationBound), which Values.check holds inside time.Duration.
func (s *Service) operationWait() time.Duration {
	bound, _ := operationBound(s.settings.LandingWait)
	return bound
}

// inForce is the registration in force of context cid of session sid for the merged view and the
// stored read, classified on conn, the replica's pinned connection, with no landing wait: neither
// reader waits, so a head whose landing its reads alone cannot prove answers unavailable with the
// retry. A pair the resolver gave from its third or fourth row is written first on conn (settle),
// and the read acts on the class it wrote; a write that another came before reads the head again.
// A context with no registration in force is refused as its class says: retired naming the
// retirement record's sequence, or unknown once the read fence over the head it classified is
// acknowledged; a fence a newer head refused classifies again.
func (s *Service) inForce(ctx context.Context, conn *bus.Client, sid, cid string) (classification, error) {
	for {
		c, err := s.classify(ctx, conn, sid, cid, "")
		if err != nil {
			return classification{}, err
		}
		switch c.class.Kind {
		case ClassUnavailable:
			s.logger.Warn("catch-up answers a read unavailable: it could not classify the context",
				"session", sid, "context", cid, "cause", c.class.Resolution.Cause, "error", c.failure)
			return classification{}, refusedWith(listenerwire.CatchupRefusalUnavailable)
		case ClassUnknown:
			if err := s.readFence(ctx, conn, c.head, readFenceUnknown); errors.Is(err, errHeadMoved) {
				continue
			} else if err != nil {
				return classification{}, err
			}
			return classification{}, refusedWith(listenerwire.CatchupRefusalUnknown)
		case ClassRetired:
			return classification{}, retired(c.class.Pair.Seq)
		}
		if !c.class.Confirms() {
			return c, nil
		}
		written, err := s.settleClassified(ctx, conn, c)
		switch {
		case err == nil:
			c.head = written
			return c, nil
		case !errors.Is(err, errHeadMoved):
			return classification{}, err
		}
	}
}

// changePosition is where h's newest change took effect on its head subject: the change's first
// own record (ownRecordOf), or 0 when the stream holds none. After a restore, neither the
// registration's old sequence nor the head's later landing bounds that first retained copy.
func (s *Service) changePosition(ctx context.Context, conn *bus.Client, h head) (uint64, error) {
	_, subject, err := headSubjects(h.sid, h.cid)
	if err != nil {
		return 0, err
	}
	record, found, err := s.ownRecordOf(ctx, conn, h, subject, h.value.Change.ID, 1)
	if err != nil || !found {
		return 0, err
	}
	return record.seq, nil
}

// operationRefusal is the refusal a context operation that failed with err answers: the refusal of
// a refusedError, or unavailable, logged, for an operation whose reads or writes failed, whose
// landing wait passed landing_wait, or that did not end within its bound.
func (s *Service) operationRefusal(err error, subject, requestID string) *listenerwire.CatchupRefusal {
	var unavailable *unavailableError
	if errors.As(err, &unavailable) {
		return s.unavailableAnswer(err)
	}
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

// commitAnswer is the commit answer of change, whose record landed at seq, under the registration
// whose resolved pair is pair and whose captured triple is watermark, never the stream's identity
// now, so every replica and every retry answers the same.
func commitAnswer(change string, seq uint64, pair native.ContextRetirementPair, watermark listenerwire.CatchupHeadWatermark) native.ContextCommitAnswer {
	return native.ContextCommitAnswer{
		Change:             change,
		Seq:                seq,
		RegistrationSeq:    pair.Seq,
		RegistrationStream: pair.Stream,
		Watermark:          watermark.ContextWatermark,
	}
}

// birthPair is the birth pair of reg, the pair its confirmation names.
func birthPair(change string, reg listenerwire.CatchupHeadRegistration) (native.ContextRetirementPair, error) {
	if reg.ContextRetirementPair == nil {
		return native.ContextRetirementPair{}, fmt.Errorf("the change %s names the registration %s, which no confirmation positions", change, reg.ID)
	}
	return *reg.ContextRetirementPair, nil
}

// foundPair is the pair the resolver gives reg against the evidence of h's context (resolve, with
// no landing wait and no sync), for a found change whose own record repeats reg, never reg's birth
// pair. A registration the resolver gives unknown is refused unknown, naming no position, which a
// reader answers only after its read fence (fencedUnknown); one it gives unavailable answers
// unavailable with its retry.
func (s *Service) foundPair(ctx context.Context, conn *bus.Client, h head, reg listenerwire.CatchupHeadRegistration) (native.ContextRetirementPair, error) {
	resolution, err := s.resolve(ctx, conn, h, reg, reg.Identity)
	if err != nil {
		return native.ContextRetirementPair{}, err
	}
	switch {
	case resolution.Outcome == listenerwire.CatchupResolutionPair && resolution.Pair != nil:
		return *resolution.Pair, nil
	case resolution.Outcome == listenerwire.CatchupResolutionUnknown:
		return native.ContextRetirementPair{}, refusedWith(listenerwire.CatchupRefusalUnknown)
	}
	s.logger.Warn("catch-up answers a found context change unavailable: it could not resolve the registration the change repeats",
		"session", h.sid, "context", h.cid, "registration", reg.ID, "cause", resolution.Cause)
	return native.ContextRetirementPair{}, refusedWith(listenerwire.CatchupRefusalUnavailable)
}

// foundAnswer is the commit answer of change, whose own record landed at seq and repeats reg, under
// the pair the resolver gives reg (foundPair).
func (s *Service) foundAnswer(ctx context.Context, conn *bus.Client, h head, change string, seq uint64, reg listenerwire.CatchupHeadRegistration) (native.ContextCommitAnswer, error) {
	pair, err := s.foundPair(ctx, conn, h, reg)
	if err != nil {
		return native.ContextCommitAnswer{}, err
	}
	return commitAnswer(change, seq, pair, reg.Watermark), nil
}

// challengedError is the answer of a registration whose context classifies unknown or retired and
// whose acknowledges does not replace that state: the challenge answer with its binding.
type challengedError struct {
	challenge native.ContextChallenge
}

func (e *challengedError) Error() string {
	return "catch-up challenges the registration: " + e.challenge.Challenge.Reason
}

// withheld is the answer of change, a registration that commits nothing under c's class: its
// challenge for an unknown or retired class, the unknown one after the read fence over c's head,
// whose refusal (errHeadMoved) sends the reader to classify again, and unavailable with its retry
// otherwise.
func (s *Service) withheld(ctx context.Context, conn *bus.Client, c classification, change string) error {
	if c.class.Kind == ClassUnavailable {
		s.logger.Warn("catch-up answers a context change unavailable: it could not classify the context",
			"session", c.head.sid, "context", c.head.cid, "change", change, "cause", c.class.Resolution.Cause, "error", c.failure)
		return refusedWith(listenerwire.CatchupRefusalUnavailable)
	}
	if c.class.Kind == ClassUnknown {
		if err := s.readFence(ctx, conn, c.head, unknownCause(ctx)); err != nil {
			return err
		}
	}
	challenge, err := c.challenge(change)
	if err != nil {
		return err
	}
	return &challengedError{challenge: challenge}
}

// settle writes the record c's registered class asks before its reader acts on it (settleClassified).
func (s *Service) settle(ctx context.Context, conn *bus.Client, c classification) error {
	_, err := s.settleClassified(ctx, conn, c)
	return err
}

func (s *Service) settleClassified(ctx context.Context, conn *bus.Client, c classification) (head, error) {
	var written head
	var err error
	if c.head.confirmed() {
		written, err = s.writeWitness(ctx, conn, c.head, c.class.Pair)
	} else {
		written, err = s.confirmAt(ctx, conn, c.head, c.class.Pair)
	}
	if errors.Is(err, bus.ErrUnacknowledged) {
		return head{}, errHeadMoved
	}
	return written, err
}

// ensureKey is step 1's store of value under key, a topic text, authority part or staged part of
// context cid of session sid, under the head at headRevision, the revision the caller's step read
// (0 for one that read none), while the key holds no value (storeFenced). A key that holds a value
// is not written over with another: a text proves itself by its key's digest, and an authority part
// was stored only with bytes that hash to the context.
func (s *Service) ensureKey(ctx context.Context, conn *bus.Client, sid, cid, key string, value []byte, headRevision uint64) error {
	return s.storeFenced(ctx, conn, sid, cid, key, value, headRevision)
}

// storeTexts stores the text of each of topics of context cid of session sid with its index keys,
// one batch for each topic, under the head at headRevision, the revision the caller's step read
// (storeTopic): step 1's store of each key that holds no value, which its caller has charged
// (chargeContextStores), or step 2's store again (again). It reads every key the batches rest on
// first, together (topicBatches), charges in one write each key they store that was not charged yet
// and holds no value, an index key gone since step 1 among them, and then sends each batch, which
// expects the head the step read. A step 1 whose byte budget refused a part of its stores reads each
// topic's keys just before that topic's batch instead, so it reads no key past the first topic it
// may not store.
func (s *Service) storeTexts(ctx context.Context, conn *bus.Client, sid, cid string, topics []string, headRevision uint64, again bool) error {
	keys := make([][]topicKey, len(topics))
	for n, topic := range topics {
		var err error
		if keys[n], err = topicKeys(sid, cid, topic); err != nil {
			return err
		}
	}
	var decided []topicDecision
	if again || !budgetRefused(ctx) {
		var err error
		if decided, err = s.topicBatches(ctx, conn, keys, again); err != nil {
			return err
		}
		var missing []contextStoreUnit
		for _, topic := range decided {
			if topic.err != nil {
				break
			}
			if len(topic.missing) > 0 {
				missing = append(missing, contextStoreUnit{keys: topic.missing})
			}
		}
		if err := s.chargeContextStores(ctx, conn, sid, cid, missing); err != nil {
			return err
		}
	}
	for n, topic := range topics {
		var first *topicDecision
		if decided != nil {
			first = &decided[n]
		}
		if err := s.storeTopic(ctx, conn, sid, cid, topic, keys[n], headRevision, again, first); err != nil {
			return err
		}
	}
	return nil
}

// refreshTexts is step 2's store again of the text of each topic of digests that context cid of
// session sid holds older than textRestoreAge, read at the leader together (readContextKeys), under
// the head at headRevision (storeAgain); a text it does not hold is left, and one whose bytes are
// not its topic's is text_missing. A change stores again each text it touches before it commits, a
// topic it stops following included: the collector keeps a text a commit of the last 72 hours
// touched, and judges it by its age.
func (s *Service) refreshTexts(ctx context.Context, conn *bus.Client, sid, cid string, digests []string, headRevision uint64) error {
	keys := make([]string, len(digests))
	subjects := make([]string, len(digests))
	for n, digest := range digests {
		key, err := native.ContextTopicKey(sid, cid, digest)
		if err != nil {
			return err
		}
		keys[n], subjects[n] = key, keyPrefix()+key
	}
	texts, err := s.readContextKeys(ctx, conn, subjects)
	if err != nil {
		return err
	}
	for n, text := range texts {
		switch {
		case !text.held || s.now().Sub(text.msg.Time) <= s.hooks.textRestoreAge():
			continue
		case !textHolds(text.msg.Data, digests[n]):
			return contextRule(native.ContextRefusalTextMissing)
		}
		if err := s.storeAgain(ctx, conn, sid, cid, keys[n], text.msg.Data, headRevision); err != nil {
			return err
		}
	}
	return nil
}

// storeAuthority stores each authority part of context cid of session sid of scope, readOnly and
// projects, whose stores its caller has charged, under the head at headRevision (ensureKey), which
// hash to cid since the endpoint checked them, and answers their number.
func (s *Service) storeAuthority(ctx context.Context, conn *bus.Client, sid, cid, scope string, readOnly bool, projects []string, headRevision uint64) (uint64, error) {
	parts, err := listenerwire.EncodeCatchupAuthorityParts(sid, scope, readOnly, projects)
	if err != nil {
		return 0, err
	}
	for n, part := range parts {
		key, err := native.ContextAuthorityKey(sid, cid, uint64(n))
		if err != nil {
			return 0, err
		}
		if err := s.ensureKey(ctx, conn, sid, cid, key, part, headRevision); err != nil {
			return 0, err
		}
	}
	return uint64(len(parts)), nil
}

// restoreAuthority is step 2 over the authority parts of scope, readOnly and projects of context cid
// of session sid: it reads them at the leader together (readContextKeys), answers authority_missing
// where one holds no value and authority_mismatch where they do not, in order, hash to cid, and
// stores again each one older than textRestoreAge, from the bytes it read, under the head at
// headRevision (storeAgain).
func (s *Service) restoreAuthority(ctx context.Context, conn *bus.Client, sid, cid, scope string, readOnly bool, projects []string, headRevision uint64) error {
	encoded, err := listenerwire.EncodeCatchupAuthorityParts(sid, scope, readOnly, projects)
	if err != nil {
		return err
	}
	subjects := make([]string, len(encoded))
	for n := range encoded {
		if subjects[n], err = native.ContextAuthorityKeySubject(sid, cid, uint64(n)); err != nil {
			return err
		}
	}
	read, err := s.readContextKeys(ctx, conn, subjects)
	if err != nil {
		return err
	}
	parts := make([][]byte, len(read))
	for n, part := range read {
		if !part.held {
			return contextRule(native.ContextRefusalAuthorityMissing)
		}
		parts[n] = part.msg.Data
	}
	if _, _, _, err := listenerwire.DecodeCatchupAuthorityParts(sid, cid, parts); err != nil {
		return contextRule(native.ContextRefusalAuthorityMismatch)
	}
	for n, part := range read {
		if s.now().Sub(part.msg.Time) <= s.hooks.textRestoreAge() {
			continue
		}
		key, err := native.ContextAuthorityKey(sid, cid, uint64(n))
		if err != nil {
			return err
		}
		if err := s.storeAgain(ctx, conn, sid, cid, key, part.msg.Data, headRevision); err != nil {
			return err
		}
	}
	return nil
}

// register admits context cid of session sid. It reads the session's verified transition history
// (readProfile) and captures the pair the registration keeps, the mailbox stream's identity and
// tail and the service's time read just before them (captureTail), before its commit. A manifest,
// where manifest is not nil, carries the registration's topics and authority in what its part
// requests stored, which register reads once the class lets the registration commit.
//
// Each turn of its loop is an attempt on the pinned connection standing at the turn's start, the
// first turn on the one the capture read. An attempt passes the session's transfer gate
// (admitTransfer) and classifies the context (classify) before it writes anything but the landing
// wait's sync, so a registration the gate refuses gets that refusal, never a challenge. It looks
// for its own change id in the head it classified and in the head subject's records, before it
// decides from the class: a found registration is answered from that change while the context
// classifies registered, and otherwise answers the class. A registered class that asks a
// confirmation or a witness record (Class.Confirms) writes it first, and the next attempt
// classifies again. A registered context takes the registered rules, except that an acknowledged
// registration not found by its change id is refused registration_moved: the challenge it answers
// no longer binds the context. A registration that would accept more than
// listenerwire.CatchupTopicsMax topics is refused too_many_topics before it stores anything. A
// registration equal to the one in force commits nothing and is answered with the resolved pair,
// the captured triple and the change id in force, a manifest's once its staged parts hash to the
// context (stagedAuthority). An unknown or retired context answers its challenge and stores
// nothing, unless acknowledges binds the state that challenge binds (classification.accepts); an
// unavailable one answers unavailable.
//
// A registration that may commit runs step 1, its topic texts with their index keys, in the order
// its request names them, and its authority parts, each stored only where its key holds no value,
// and the next attempt classifies again on the read its commit is conditional on, so no class read
// before step 1 decides a commit; that attempt's step 2 then stores again each text, index key and
// authority part it relies on, the texts of the topics it stops following among them, that is
// older than textRestoreAge, and stores, charged, each index key of its topics gone since step 1
// (restoreRegistration). An acknowledged registration over a key that holds no value stores nothing
// in step 1: in one attempt, with no second classification, it writes the creation record
// conditional on the binding's revision, then those stores and stores again under it, then the
// commit conditional on that record's revision. A key store that finds no head ends the attempt.
// The count rests on the session's slot record (readSlots): a context it does not list takes a new
// slot, refused too_many_contexts where the record's other entries reach Settings.ContextCap once
// those of retired contexts are taken out (slotsAtCap), and the count confirms nothing and collects
// nothing. The commit writes the slot record with the context's entry and the head in one atomic
// batch, each conditional on its own revision (commitWithSlot), so two registrations racing for the
// last slot, on one replica or two, cannot both take it, another session's writes refuse neither,
// and a refused batch ends the attempt. A moved session's attempt passes the transfer gate on the
// slot record it reads first (transferGate), and an activation's batch writes the session's
// activation latch in the slot record; under an activated transfer key, a batch whose slot record,
// read just before it, holds no latch or one below the move's place, as a restore leaves it, writes
// that latch back from the key, each such batch it hands to the bus counted in
// TransferLatchWrittenBackSeries and logged as an error from its own answer, sent or not, unless
// that answer is the server's refusal (batchRefused).
// The slot record the batch is conditional on is read again
// just before it, and a latch there that holds the activation's place back ends the attempt; an
// activation committed after that read moved the slot record and refuses the batch, so two contexts
// cannot both activate one transfer: the next attempt's gate finds the latch and the registration is
// ordinary. Step 1 runs again when the topics it stores differ from those it stored, as an ordinary
// registration's after an activation's. The next attempt classifies again, so an acknowledged
// registration whose creation record stands when its commit is refused answers that record's
// challenge. It answers once its record has landed and its confirmation names that position; a
// commit whose connection has ended answers unavailable, and one whose answer was lost is read back
// by the next attempt.
func (s *Service) register(ctx context.Context, sid, cid string, request listenerwire.CatchupRegisterRequest, manifest *native.ContextManifest) (listenerwire.CatchupRegisterResult, error) {
	ctx, budgetRequest, ownsBudget := s.beginContextBudgetRequest(ctx, sid, cid)
	if ownsBudget {
		defer func() { budgetRequest.finish(time.Now()) }()
	}
	conn, err := s.pinned()
	if err != nil {
		return listenerwire.CatchupRegisterResult{}, err
	}
	if err := s.refuseContextHold(ctx, conn, sid, cid); err != nil {
		return listenerwire.CatchupRegisterResult{}, err
	}
	gate, err := s.registrationGate(ctx, sid)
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
	requested, err := requestedDigests(request, manifest)
	if err != nil {
		return listenerwire.CatchupRegisterResult{}, err
	}
	read, stored := manifest == nil, false
	var parts uint64
	var storedTopics []string
	for turn := 0; ; turn++ {
		if turn > 0 {
			if conn, err = s.pinned(); err != nil {
				return listenerwire.CatchupRegisterResult{}, err
			}
		}
		var activated *activation
		var keyLatch *listenerwire.CatchupSlotLatch
		if gate.moved {
			slots, _, err := s.readSlots(ctx, conn, sid)
			if err != nil {
				return listenerwire.CatchupRegisterResult{}, err
			}
			if activated, keyLatch, err = s.transferGate(ctx, conn, sid, gate, slots); err != nil {
				return listenerwire.CatchupRegisterResult{}, err
			}
		}
		c, err := s.classify(ctx, conn, sid, cid, landingStep2)
		if err != nil {
			return listenerwire.CatchupRegisterResult{}, err
		}
		h := c.head
		if err := s.registrationLookupEvidence(ctx, conn, &c, request.Acknowledges); err != nil {
			return listenerwire.CatchupRegisterResult{}, err
		}
		h.anchor = c.landed.anchor
		reg, found, err := s.registrationOfChange(ctx, conn, h, subject, request.Change)
		if err != nil {
			return listenerwire.CatchupRegisterResult{}, err
		}
		if !found && request.ExpectsChange != nil && c.class.Kind == ClassRegistered {
			current := h.change()
			if current != *request.ExpectsChange {
				return listenerwire.CatchupRegisterResult{}, contextRule(native.ContextRefusalRegistrationMoved)
			}
		}
		if !found && request.Acknowledges != nil && c.class.Kind == ClassRegistered {
			return listenerwire.CatchupRegisterResult{}, contextRule(native.ContextRefusalRegistrationMoved)
		}
		replacing := false
		switch {
		case c.class.Kind == ClassRegistered && c.class.Confirms():
			if err := s.settle(ctx, conn, c); err != nil && !errors.Is(err, errHeadMoved) {
				return listenerwire.CatchupRegisterResult{}, err
			}
			continue
		case found && c.class.Kind == ClassRegistered:
			resolved := c.class.Pair
			if reg.ID != h.value.Registration.ID {
				resolved, err = s.foundPair(ctx, conn, h, reg)
				if err = s.fencedUnknown(ctx, conn, h, err); errors.Is(err, errHeadMoved) {
					continue
				} else if err != nil {
					return listenerwire.CatchupRegisterResult{}, err
				}
			}
			return s.registrationResult(ctx, conn, sid, cid, request.Change, h.revision, resolved, reg)
		case found:
			if err := s.withheld(ctx, conn, c, request.Change); !errors.Is(err, errHeadMoved) {
				return listenerwire.CatchupRegisterResult{}, err
			}
			continue
		case c.class.Kind == ClassUnknown || c.class.Kind == ClassRetired:
			if replacing, err = c.accepts(request.Acknowledges); err != nil {
				return listenerwire.CatchupRegisterResult{}, err
			}
			if !replacing {
				if err := s.withheld(ctx, conn, c, request.Change); !errors.Is(err, errHeadMoved) {
					return listenerwire.CatchupRegisterResult{}, err
				}
				continue
			}
		case c.class.Kind != ClassRegistered:
			return listenerwire.CatchupRegisterResult{}, s.withheld(ctx, conn, c, request.Change)
		}
		if replacing {
			if err := s.registrationEvidenceUnchanged(ctx, conn, c); err != nil {
				return listenerwire.CatchupRegisterResult{}, err
			}
		}
		accepted := requested
		if activated != nil {
			if accepted, err = topicDigests(activated.followed); err != nil {
				return listenerwire.CatchupRegisterResult{}, err
			}
		}
		if len(accepted) > listenerwire.CatchupTopicsMax {
			return listenerwire.CatchupRegisterResult{}, contextRule(native.ContextRefusalTooManyTopics)
		}
		if !replacing && activated == nil && slices.Equal(h.value.Registration.Accepted, accepted) && slices.Equal(h.value.Follows, accepted) {
			if !read {
				if _, _, _, err := s.stagedAuthority(ctx, conn, sid, cid, *manifest); err != nil {
					return listenerwire.CatchupRegisterResult{}, err
				}
			}
			return s.registrationResult(ctx, conn, sid, cid, h.value.Registration.ID, h.revision, c.class.Pair, h.value.Registration)
		}
		if !read {
			if request, err = s.manifestRequest(ctx, conn, sid, cid, request, *manifest); err != nil {
				return listenerwire.CatchupRegisterResult{}, err
			}
			read = true
		}
		topics := request.Topics
		if activated != nil {
			topics = activated.followed
		}
		empty := h.value == nil && h.creation == nil
		if stored && !slices.Equal(storedTopics, topics) {
			stored = false
		}
		if !stored && !(replacing && empty) {
			parts, err = s.storeRegistration(ctx, conn, h, request, topics)
			if errors.Is(err, errNoLiveHead) || errors.Is(err, errHeadMoved) {
				continue
			}
			if err != nil {
				return listenerwire.CatchupRegisterResult{}, err
			}
			stored, storedTopics = true, topics
			continue
		}
		if replacing && empty {
			if h, err = s.createHead(ctx, conn, h); errors.Is(err, errHeadMoved) {
				continue
			}
			if err != nil {
				return listenerwire.CatchupRegisterResult{}, err
			}
			parts, err = s.storeRegistration(ctx, conn, h, request, topics)
			if errors.Is(err, errNoLiveHead) || errors.Is(err, errHeadMoved) {
				continue
			}
			if err != nil {
				return listenerwire.CatchupRegisterResult{}, err
			}
			stored, storedTopics = true, topics
		}
		if err := s.restoreRegistration(ctx, conn, h, request, topics, accepted); errors.Is(err, errNoLiveHead) || errors.Is(err, errHeadMoved) {
			continue
		} else if err != nil {
			return listenerwire.CatchupRegisterResult{}, err
		}
		_, origin, err := s.bucketGeneration(ctx, conn)
		if err != nil {
			return listenerwire.CatchupRegisterResult{}, err
		}
		slots, slotRevision, err := s.readSlots(ctx, conn, sid)
		if err != nil {
			return listenerwire.CatchupRegisterResult{}, err
		}
		if activated != nil && latchHolds(slots.Latch, activated.latch.Place) {
			continue
		}
		slots, full, err := s.slotsAtCap(ctx, conn, sid, cid, slots, slotRevision)
		if errors.Is(err, errHeadMoved) {
			continue
		}
		if err != nil {
			return listenerwire.CatchupRegisterResult{}, err
		}
		if full {
			return listenerwire.CatchupRegisterResult{}, s.tooManyContexts()
		}
		value := registrationHead(h, request.Change, origin, accepted, parts, pair, activated)
		next := withSlot(slots, cid, request.Change)
		if activated != nil {
			latch := activated.latch
			next.Latch = &latch
		}
		var writtenBack func(error)
		if keyLatch != nil && !latchHolds(slots.Latch, gate.place) {
			next.Latch = keyLatch
			writtenBack = func(answer error) {
				if batchRefused(answer) {
					return
				}
				s.transferLatchWrittenBack.Inc()
				s.logger.Error("catch-up wrote back a moved session's activation latch that its slot record lacked, which has one of these causes: a restore of envoy_context_records that envoy_transfers did not share, a restore of envoy_transfers to before an operator's or a fault's delete of the session's transfer key after the collector deleted the session's slot record, or an operator's write or a fault",
					"session", sid, "transfer_id", keyLatch.Transfer, "place", keyLatch.Place, "confirmed", answer == nil)
			}
		}
		s.hooks.recordWrites(ctx, subject)
		revision, err := s.commitWithSlot(ctx, conn, h, value, next, slotRevision, writtenBack)
		if errors.Is(err, errHeadMoved) {
			continue
		}
		var refused *refusedError
		if err != nil {
			if errors.As(err, &refused) || errors.Is(err, bus.ErrConnectionEnded) {
				return listenerwire.CatchupRegisterResult{}, err
			}
			s.logger.Info("catch-up reads back a registration whose commit it could not confirm", "key", key, "change", request.Change, "error", err)
			continue
		}
		committed := h
		committed.revision, committed.value, committed.creation, committed.marker, committed.body = revision, &value, nil, false, nil
		landed, err := s.awaitLanding(ctx, conn, committed, landingStep2)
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
		resolved, err := birthPair(request.Change, confirmed.value.Registration)
		if err != nil {
			return listenerwire.CatchupRegisterResult{}, err
		}
		return s.registrationResult(ctx, conn, sid, cid, request.Change, confirmed.revision, resolved, confirmed.value.Registration)
	}
}

// requestedDigests is the digest of each topic a registration accepts, each once in bytewise order:
// its request's topics, or each topic its manifest follows.
func requestedDigests(request listenerwire.CatchupRegisterRequest, manifest *native.ContextManifest) ([]string, error) {
	if manifest == nil {
		return topicDigests(request.Topics)
	}
	digests := make([]string, 0, len(manifest.Topics))
	for _, topic := range manifest.Topics {
		if topic.Follows {
			digests = append(digests, topic.Digest)
		}
	}
	slices.Sort(digests)
	return slices.Compact(digests), nil
}

// storeRegistration is a registration's step 1 under h: it charges in one write each key it stores,
// in the order the request names them (chargeContextStores), and stores the text of each of topics
// with its index keys (storeTexts) and each authority part of request's scope (storeAuthority), whose
// number it answers, each only where its key holds no value and fenced on h's revision.
func (s *Service) storeRegistration(ctx context.Context, conn *bus.Client, h head, request listenerwire.CatchupRegisterRequest, topics []string) (uint64, error) {
	topicsToStore, err := contextTopicUnits(h.sid, h.cid, topics)
	if err != nil {
		return 0, err
	}
	authorityToStore, err := contextAuthorityUnits(h.sid, h.cid, request.Scope, request.ReadOnly, request.Projects)
	if err != nil {
		return 0, err
	}
	if err := s.chargeContextStores(ctx, conn, h.sid, h.cid, append(topicsToStore, authorityToStore...)); err != nil {
		return 0, err
	}
	if err := s.storeTexts(ctx, conn, h.sid, h.cid, topics, h.revision, false); err != nil {
		return 0, err
	}
	return s.storeAuthority(ctx, conn, h.sid, h.cid, request.Scope, request.ReadOnly, request.Projects, h.revision)
}

// restoreRegistration is a registration's step 2 under h, the head its commit is conditional on,
// before that commit: it stores again, where older than textRestoreAge, the text and index keys of
// each of topics (storeTexts), the text of each topic h follows that accepted leaves out
// (refreshTexts) and the authority parts of request's scope (restoreAuthority), each fenced on h's
// revision.
func (s *Service) restoreRegistration(ctx context.Context, conn *bus.Client, h head, request listenerwire.CatchupRegisterRequest, topics, accepted []string) error {
	if err := s.storeTexts(ctx, conn, h.sid, h.cid, topics, h.revision, true); err != nil {
		return err
	}
	if h.value != nil {
		dropped := slices.DeleteFunc(slices.Clone(h.value.Follows), func(digest string) bool { return slices.Contains(accepted, digest) })
		if err := s.refreshTexts(ctx, conn, h.sid, h.cid, dropped, h.revision); err != nil {
			return err
		}
	}
	return s.restoreAuthority(ctx, conn, h.sid, h.cid, request.Scope, request.ReadOnly, request.Projects, h.revision)
}

// createHead stores the creation record in h's key, which holds no value, through the guard
// (createIfAbsent), conditional on h's revision, 0 or the delete marker's, and answers the head it
// then holds. It is an ordinary write, which the full bucket's refusal answers unavailable
// (fullBucket). The session's slot record at the cap (slotsAtCap) first refuses the registration
// too_many_contexts, so a registration that cannot take a slot writes nothing. A key the guard finds
// at another revision, a value there or a delete marker that came or expired since h was read, a
// write refused or one whose acknowledgement does not come within recordAttemptWait is errHeadMoved:
// the caller reads the key again. A key whose record the leader cannot read is
// bus.ErrUnreadableSubject, and stores nothing.
func (s *Service) createHead(ctx context.Context, conn *bus.Client, h head) (head, error) {
	slots, slotRevision, err := s.readSlots(ctx, conn, h.sid)
	if err != nil {
		return head{}, err
	}
	if _, full, err := s.slotsAtCap(ctx, conn, h.sid, h.cid, slots, slotRevision); err != nil {
		return head{}, err
	} else if full {
		return head{}, s.tooManyContexts()
	}
	creation := listenerwire.CatchupContextCreation{Create: true}
	body, err := listenerwire.EncodeCatchup(creation)
	if err != nil {
		return head{}, err
	}
	key, err := native.ContextHeadKey(h.sid, h.cid)
	if err != nil {
		return head{}, err
	}
	revision, err := s.createIfAbsent(ctx, conn, contextRecordsStream, keyPrefix()+key, kindCreation, func(ctx context.Context, expected uint64) (uint64, error) {
		if expected != h.revision {
			return 0, errHeadMoved
		}
		s.hooks.bucketWrites(ctx, keyPrefix()+key)
		if err := s.beforeBucketSend(ctx, keyPrefix()+key, false); err != nil {
			return 0, err
		}
		attempt, cancel := context.WithTimeout(ctx, s.hooks.recordAttemptWait())
		defer cancel()
		if err := s.hooks.conditional(attempt, kindCreation, keyPrefix()+key, expected); err != nil {
			return 0, err
		}
		return conn.UpdateKey(attempt, native.ContextRecordsBucket, key, body, expected)
	})
	if errors.Is(err, errHeadMoved) || errors.Is(err, bus.ErrSubjectExists) || errors.Is(err, bus.ErrWrongLastSequence) || errors.Is(err, bus.ErrSubjectInFlight) || errors.Is(err, bus.ErrUnacknowledged) {
		return head{}, errHeadMoved
	}
	if err != nil {
		return head{}, s.fullBucket(fmt.Errorf("store the creation record of %s: %w", key, err))
	}
	h.revision, h.marker, h.creation, h.value, h.body = revision, false, &creation, nil, body
	return h, nil
}

// ContextCapRefusalsSeries counts the registrations refused too_many_contexts, one for each refusal.
const ContextCapRefusalsSeries = "envoy_catchup_context_cap_refusals_total"

// batchBusyWait is how long a registration waits, after the stream refused its batch while another
// write of its subjects was in flight or at its limit of open batches, before it sends it again.
const batchBusyWait = 250 * time.Millisecond

// tooManyContexts is the refusal of a registration that finds no slot, counted in
// ContextCapRefusalsSeries.
func (s *Service) tooManyContexts() error {
	s.contextCapRefusals.Inc()
	return contextRule(native.ContextRefusalTooManyContexts)
}

func (s *Service) readSlots(ctx context.Context, conn *bus.Client, sid string) (listenerwire.CatchupSlotRecord, uint64, error) {
	slots, revision, _, err := s.readSlotRecord(ctx, conn, sid)
	return slots, revision, err
}

func (s *Service) readSlotRecord(ctx context.Context, conn *bus.Client, sid string) (listenerwire.CatchupSlotRecord, uint64, []byte, error) {
	key, err := native.ContextSlotKey(sid)
	if err != nil {
		return listenerwire.CatchupSlotRecord{}, 0, nil, err
	}
	msg, read, err := s.readKey(ctx, conn, contextRecordsStream, keyPrefix()+key, ReadMissKey)
	if err != nil {
		return listenerwire.CatchupSlotRecord{}, 0, nil, fmt.Errorf("read the slot record %s: %w", key, err)
	}
	if read != keyFound {
		return listenerwire.CatchupSlotRecord{}, 0, nil, nil
	}
	slots, err := listenerwire.DecodeCatchup[listenerwire.CatchupSlotRecord](msg.Data)
	if err != nil {
		return listenerwire.CatchupSlotRecord{}, 0, nil, fmt.Errorf("the slot record %s at %d: %w", key, msg.Sequence, err)
	}
	return slots, msg.Sequence, msg.Data, nil
}

func (s *Service) validateSlot(ctx context.Context, conn *bus.Client, sid string, revision uint64, body []byte) error {
	key, err := native.ContextSlotKey(sid)
	if err != nil {
		return err
	}
	if revision == 0 {
		body, err = listenerwire.EncodeCatchup(listenerwire.CatchupSlotRecord{Slots: []listenerwire.CatchupSlot{}})
		if err != nil {
			return err
		}
	}
	s.hooks.bucketWrites(ctx, keyPrefix()+key)
	var ack bus.StoredAck
	send := func(ctx context.Context, expected uint64) (uint64, error) {
		attempt, cancel := context.WithTimeout(ctx, s.hooks.recordAttemptWait())
		defer cancel()
		if err := s.hooks.conditional(attempt, writeKindAt(revision, kindSlotFirst, kindValidationWrite), keyPrefix()+key, expected); err != nil {
			return 0, err
		}
		ack, err = conn.UpdateKeyAck(attempt, native.ContextRecordsBucket, key, body, expected)
		return ack.Sequence, err
	}
	if revision == 0 {
		_, err = s.createIfAbsent(ctx, conn, contextRecordsStream, keyPrefix()+key, kindSlotFirst, send)
	} else {
		_, err = send(ctx, revision)
	}
	switch {
	case errors.Is(err, bus.ErrWrongLastSequence), errors.Is(err, bus.ErrSubjectInFlight), errors.Is(err, bus.ErrSubjectExists), errors.Is(err, bus.ErrCreateUnknown):
		return errHeadMoved
	case err != nil:
		return fmt.Errorf("store the slot record %s again at %d: %w", key, revision, err)
	case ack.Duplicate:
		return errHeadMoved
	}
	return nil
}

// slotsAtCap is slots, session sid's slot record as read at revision, as a registration of context
// cid commits it, and whether it leaves cid no slot. The count is the entries: only where they reach
// Settings.ContextCap does it read each other entry's head at the leader, and it takes out each
// entry whose head key's value, once it has landed, is a retirement of the entry's own
// registration or of a later one. A context the record lists keeps its own entry and never lacks a
// slot, but its registration at the cap takes out the others' entries all the same. A registration
// commits its entry in the same batch as its head, so one later than the entry this copy lists
// committed after revision, and a registration's identity names its commit's revision; a head that
// names another registration committed at or below revision is older than the entry, read from a
// deposed leader, and keeps it, as does a head read that answers no message or a delete marker. A
// retirement writes no slot record, so its entry leaves here, at the session's next registration
// that reaches the cap. A retirement that moved while its landing was awaited is errHeadMoved, and
// the caller decides again.
func (s *Service) slotsAtCap(ctx context.Context, conn *bus.Client, sid, cid string, slots listenerwire.CatchupSlotRecord, revision uint64) (listenerwire.CatchupSlotRecord, bool, error) {
	if len(slots.Slots) < s.settings.ContextCap {
		return slots, false, nil
	}
	listed := false
	held := make([]listenerwire.CatchupSlot, 0, len(slots.Slots))
	for _, slot := range slots.Slots {
		if slot.Context == cid {
			listed = true
			held = append(held, slot)
			continue
		}
		h, err := s.readHead(ctx, conn, sid, slot.Context)
		if err != nil {
			return listenerwire.CatchupSlotRecord{}, false, err
		}
		if h.value == nil || h.value.Status != listenerwire.CatchupStatusRetired ||
			h.value.Registration.ID != slot.Change && registrationRevision(h) <= revision {
			held = append(held, slot)
			continue
		}
		landed, err := s.awaitLanding(ctx, conn, h, landingStep2)
		if err != nil {
			return listenerwire.CatchupSlotRecord{}, false, err
		}
		if landed.stale {
			return listenerwire.CatchupSlotRecord{}, false, errHeadMoved
		}
	}
	slots.Slots = held
	return slots, !listed && len(held) >= s.settings.ContextCap, nil
}

// registrationRevision is the revision of the commit of the registration h holds: its identity's,
// or h's own where the identity is still null, in the commit itself.
func registrationRevision(h head) uint64 {
	if named := h.value.Registration.Identity.Revision; named != nil {
		return *named
	}
	return h.revision
}

// withSlot is slots with context cid's entry naming change, the registration that commits it: the
// context's own entry written again, or a new one.
func withSlot(slots listenerwire.CatchupSlotRecord, cid, change string) listenerwire.CatchupSlotRecord {
	entries := slices.DeleteFunc(slices.Clone(slots.Slots), func(slot listenerwire.CatchupSlot) bool { return slot.Context == cid })
	slots.Slots = append(entries, listenerwire.CatchupSlot{Context: cid, Change: change})
	return slots
}

// registrationHead is the commit of the registration change of h's context accepting the topics
// whose digests are accepted, with parts authority parts and the pair it captured: registered, with
// no position yet, following its accepted set, touching each topic of that set and each the context
// followed before that the set leaves out, and with no lost member. Both its identities name the
// new commit, under origin, the bucket's logical generation, and no witness. An activation's names
// the transfer and, as its place, the place of the latch the same batch writes.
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
			Watermark: listenerwire.CatchupHeadWatermark{MailboxStreamID: pair.identity, ContextWatermark: native.ContextWatermark{Seq: pair.tail, At: pair.at}},
		},
		Follows: accepted,
		Change:  listenerwire.CatchupHeadChange{ID: change, Identity: identity, Kind: listenerwire.CatchupChangeRegistration, Topics: touches(before, accepted, named)},
		Parts:   parts,
	}
	if activated != nil {
		transfer, place := activated.transfer, activated.latch.Place
		value.Registration.Transfer, value.Registration.Place = &transfer, &place
	}
	return value
}

// commitWithSlot commits value, a registration's commit on h, with slots, the session's slot record
// holding that registration's entry, in one atomic batch on conn (bus.PublishBatch), as an ordinary
// write: the slot record conditional on slotRevision, its own revision, and then the head
// conditional on h's revision, each on its own subject, the head naming that revision as its
// expected_revision. The batch commits whole or not at all, so no entry exists whose head did not
// land. Where the session holds no slot record (slotRevision 0) it goes through the guard
// (createIfAbsent), its slot record expecting 0 or the delete marker's revision that the guard reads.
// A batch the stream refused while another write of its subjects was in flight or at its limit of
// open batches is sent again after batchBusyWait, until ctx ends. It answers the head's revision,
// or errHeadMoved where the batch must be decided again from fresh reads: an expectation it carried
// was refused or the guard found a value. A slot record the guard cannot read and the full bucket's
// refusal (fullBucket) are answered unavailable. So is a first slot record's batch refused at
// sequence 0, unless a read of the head finds it moved from h's revision: that refusal names no
// subject, and a head whose delete marker expired draws it too. A batch whose answer was lost is
// bus.ErrUnacknowledged, which the caller resolves by reading the head again. answered, where not
// nil, is told how each send of the batch ended, the stream's answer or the refusal that kept it
// unsent, as the send returns, before a read again can end the commit with another error.
func (s *Service) commitWithSlot(ctx context.Context, conn *bus.Client, h head, value listenerwire.CatchupContextHead, slots listenerwire.CatchupSlotRecord, slotRevision uint64, answered func(error)) (uint64, error) {
	value.ExpectedRevision = h.revision
	body, err := listenerwire.EncodeCatchup(value)
	if err != nil {
		return 0, fmt.Errorf("encode the head of %s.%s: %w", h.sid, h.cid, err)
	}
	record, err := listenerwire.EncodeCatchup(slots)
	if err != nil {
		return 0, fmt.Errorf("encode the slot record of %s: %w", h.sid, err)
	}
	headKey, err := native.ContextHeadKey(h.sid, h.cid)
	if err != nil {
		return 0, err
	}
	slotKey, err := native.ContextSlotKey(h.sid)
	if err != nil {
		return 0, err
	}
	headSubject, slotSubject := keyPrefix()+headKey, keyPrefix()+slotKey
	var headRevision uint64
	var sent bool
	send := func(ctx context.Context, expected uint64) (_ uint64, err error) {
		sent = true
		if answered != nil {
			defer func() { answered(err) }()
		}
		s.hooks.bucketWrites(ctx, slotSubject)
		s.hooks.bucketWrites(ctx, headSubject)
		if err := s.beforeBucketSend(ctx, headSubject, true); err != nil {
			return 0, err
		}
		attempt, cancel := context.WithTimeout(ctx, s.hooks.recordAttemptWait())
		defer cancel()
		if err := s.hooks.conditional(attempt, writeKindAt(slotRevision, kindSlotFirst, kindSlotWrite), slotSubject, expected); err != nil {
			return 0, err
		}
		if err := s.hooks.conditional(attempt, kindHeadCommit, headSubject, h.revision); err != nil {
			return 0, err
		}
		seqs, err := conn.PublishBatch(attempt, contextRecordsStream, []bus.BatchMessage{
			{Subject: slotSubject, Data: record, ExpectedSubjectSeq: expected},
			{Subject: headSubject, Data: body, ExpectedSubjectSeq: h.revision},
		})
		if err != nil {
			return 0, err
		}
		headRevision = seqs[1]
		return seqs[0], nil
	}
	for {
		if err := headWriteError(ctx); err != nil {
			return 0, err
		}
		sent = false
		if slotRevision == 0 {
			_, err = s.createIfAbsent(ctx, conn, contextRecordsStream, slotSubject, kindSlotFirst, send)
		} else {
			_, err = send(ctx, slotRevision)
		}
		if errors.Is(err, bus.ErrSubjectInFlight) {
			err = bus.ErrBatchBusy
		}
		if !errors.Is(err, bus.ErrBatchBusy) {
			break
		}
		s.logger.Info("catch-up sends a context's batch again: the stream refused it while another write of its subjects was in flight or at its limit of open batches",
			"session", h.sid, "context", h.cid, "error", err)
		wait := time.NewTimer(batchBusyWait)
		select {
		case <-wait.C:
		case <-ctx.Done():
			wait.Stop()
			return 0, fmt.Errorf("commit the head of %s.%s at %d with its slot record: %w", h.sid, h.cid, h.revision, err)
		}
		current, err := s.readHead(ctx, conn, h.sid, h.cid)
		if err != nil {
			return 0, err
		}
		if current.revision != h.revision {
			return 0, errHeadMoved
		}
		_, revision, err := s.readSlots(ctx, conn, h.sid)
		if err != nil {
			return 0, err
		}
		if revision != slotRevision {
			return 0, errHeadMoved
		}
	}
	switch {
	case err == nil:
		return headRevision, nil
	case errors.Is(err, bus.ErrBatchConflict), errors.Is(err, bus.ErrSubjectExists):
		return 0, errHeadMoved
	case errors.Is(err, bus.ErrUnreadableSubject):
		if sent && h.revision != 0 {
			current, readErr := s.readHead(ctx, conn, h.sid, h.cid)
			if readErr == nil && current.revision != h.revision {
				return 0, errHeadMoved
			}
			err = errors.Join(err, readErr)
		}
		return 0, fmt.Errorf("commit the head of %s.%s at %d with its slot record's first write: %w: %w", h.sid, h.cid, h.revision, refusedWith(listenerwire.CatchupRefusalUnavailable), err)
	}
	return 0, s.fullBucket(fmt.Errorf("commit the head of %s.%s at %d with its slot record: %w", h.sid, h.cid, h.revision, err))
}

// batchRefused reports whether answer, a batch's own answer (bus.PublishBatch), is a refusal that
// the server answered, which stored nothing: a refused expectation, a write in flight or the
// stream's limit of open batches, a refusal of the stream, the full bucket's among them, and a
// subject that no stream captures. A batch acknowledged, unanswered or not sent is none.
func batchRefused(answer error) bool {
	return errors.Is(answer, bus.ErrBatchConflict) || errors.Is(answer, bus.ErrBatchBusy) || errors.Is(answer, bus.ErrStreamRefused) || errors.Is(answer, bus.ErrNoStreamResponder)
}

// registrationLookupEvidence obtains source progress only when an acknowledgement can authorize
// replacement. A read-only recovery challenge does not depend on historical absence.
func (s *Service) registrationLookupEvidence(ctx context.Context, conn *bus.Client, c *classification, acknowledgement *native.ContextBinding) error {
	if c.class.Kind != ClassUnknown && c.class.Kind != ClassRetired {
		return nil
	}
	authorizes, err := c.accepts(acknowledgement)
	if err != nil || !authorizes || c.landed.anchor.seq != 0 {
		return err
	}
	wait, cancel := context.WithTimeout(ctx, s.settings.LandingWait)
	defer cancel()
	epoch, err := s.currentHeadEpoch(wait, conn)
	if err != nil {
		return err
	}
	revision, err := s.sync(wait, conn)
	if err != nil {
		return err
	}
	var anchor landingAnchor
	landed, err := s.awaitLandedOn(wait, landingStep2, func(read context.Context) (bool, error) {
		var err error
		anchor, err = s.syncLanded(read, conn, epoch, revision)
		return anchor.seq != 0, err
	})
	if err != nil {
		return err
	}
	if !landed {
		return errLandingWait
	}
	c.landed.anchor = anchor
	return s.registrationEvidenceUnchanged(ctx, conn, *c)
}

func (s *Service) registrationEvidenceUnchanged(ctx context.Context, conn *bus.Client, c classification) error {
	bucket, err := conn.StreamStatus(ctx, contextRecordsStream, "")
	if err != nil {
		return err
	}
	notifications, err := conn.StreamStatus(ctx, bus.Stream, "")
	if err != nil {
		return err
	}
	h, err := s.readHead(ctx, conn, c.head.sid, c.head.cid)
	if err != nil {
		return err
	}
	history, err := listenerwire.DecodeRecoveryChain(bus.Stream, notifications.ID, notifications.Metadata)
	if err != nil {
		return err
	}
	if h.revision != c.head.revision || bucket.ID != c.generation || notifications.ID != c.history.Identity || !slices.Equal(history.Links(), c.history.Links()) {
		return errHeadMoved
	}
	epoch, err := headEpochOf(bucket, notifications)
	if err != nil {
		return err
	}
	if !c.epoch.same(epoch) {
		return errEpochChanged
	}
	_, err = s.unchangedEpoch(ctx, ctx, conn, epoch, landing{})
	return err
}

// registrationOfChange is the registration change committed on h's context, and whether one did:
// the registration in force when its id is change, read from the head's descriptor whatever its
// records have left; else the registration of change's own record on the head subject
// (ownRecordOf), with the position its confirmation names, which a later registration replaced
// since. A change whose own record the stream no longer holds is found nowhere, though a
// confirmation or a witness record that repeats it stays.
func (s *Service) registrationOfChange(ctx context.Context, conn *bus.Client, h head, subject, change string) (listenerwire.CatchupHeadRegistration, bool, error) {
	if h.value != nil && h.value.Registration.ID == change {
		return h.value.Registration, true, nil
	}
	record, found, err := s.ownRecordOf(ctx, conn, h, subject, change, 1)
	if err != nil || !found || record.value.Change.Kind != listenerwire.CatchupChangeRegistration {
		return listenerwire.CatchupHeadRegistration{}, false, err
	}
	for from := record.seq; ; {
		confirmation, found, err := s.firstRecordOf(ctx, conn, h, subject, change, from)
		if err != nil {
			return listenerwire.CatchupHeadRegistration{}, false, err
		}
		if !found {
			return listenerwire.CatchupHeadRegistration{}, false, fmt.Errorf("the registration %s on %s holds no confirmation the stream still holds", change, subject)
		}
		if confirmation.value.Registration.ContextRetirementPair != nil {
			return confirmation.value.Registration, true, nil
		}
		from = confirmation.seq + 1
	}
}

// registrationResult is the answer of change, a registration of context cid of session sid, under
// reg, whose resolved pair is resolved: its commit answer, whose seq and registration_seq are both
// that pair's sequence, the triple reg captured, its mailbox_stream_id included, never a capture of
// today, the transfer reg activated with its place and reg's accepted set, and the first watermark
// (firstWatermark) anchored at anchor. A retry of a registration so returns the triple and the
// place its descriptor holds.
func (s *Service) registrationResult(ctx context.Context, conn *bus.Client, sid, cid, change string, anchor uint64, resolved native.ContextRetirementPair, reg listenerwire.CatchupHeadRegistration) (listenerwire.CatchupRegisterResult, error) {
	accountedSeq, accountedAt, err := s.firstWatermark(ctx, conn, sid, cid, anchor, resolved.Seq, reg)
	if err != nil {
		return listenerwire.CatchupRegisterResult{}, err
	}
	var accepted []string
	if reg.Transfer != nil {
		accepted = sortedDigests(reg.Accepted)
	}
	return listenerwire.CatchupRegisterResult{
		Commit:          commitAnswer(change, resolved.Seq, resolved, reg.Watermark),
		MailboxStreamID: reg.Watermark.MailboxStreamID,
		AccountedSeq:    accountedSeq,
		AccountedAt:     accountedAt,
		Transfer:        reg.Transfer,
		Place:           reg.Place,
		Accepted:        accepted,
	}, nil
}

func (s *Service) firstWatermark(ctx context.Context, conn *bus.Client, sid, cid string, anchor, seq uint64, reg listenerwire.CatchupHeadRegistration) (uint64, time.Time, error) {
	if reg.Transfer != nil && reg.Transfer.FloorUnknown {
		return 0, time.Time{}, nil
	}
	heads, err := s.sessionContexts(ctx, conn, sid, anchor)
	if err != nil {
		return 0, time.Time{}, err
	}
	physical := uint64(0)
	for _, h := range heads {
		if h.cid == cid && h.value != nil && h.value.Registration.ID == reg.ID {
			physical = h.revision
		}
	}
	revision := contextstate.Revision(reg.Identity, physical)
	accountedSeq, at := reg.Watermark.Seq, reg.Watermark.At
	own, ownHeld, err := s.position(ctx, conn, sid, cid)
	if err != nil {
		return 0, time.Time{}, fmt.Errorf("read the position of context %s: %w", cid, err)
	}
	ownHeld = ownHeld && own.MailboxStreamID == reg.Watermark.MailboxStreamID && !own.AccountedAt.IsZero()
	if ownHeld {
		accountedSeq = min(accountedSeq, own.AccountedSeq)
		if own.AccountedAt.Before(at) {
			at = own.AccountedAt
		}
	}
	for _, h := range heads {
		if h.cid == cid {
			if ownHeld {
				continue
			}
			before, found, err := s.registrationBefore(ctx, conn, h, reg, physical)
			if err != nil {
				return 0, time.Time{}, err
			}
			if !found || before != listenerwire.CatchupStatusUnknown {
				return 0, time.Time{}, nil
			}
			continue
		}
		earlier := h.value != nil && identityBefore(h.value.Registration.Identity, h.revision, reg.Identity.Origin, revision)
		firstRegistration := h.value != nil && registrationBeforeImage(h.value, h.revision, h.value.Registration, h.revision) &&
			h.value.StatusBefore == listenerwire.CatchupStatusUnknown
		unlandedCreation := false
		if !earlier {
			earlier, err = s.headBefore(ctx, conn, h, seq)
			if err != nil {
				if firstRegistration && errors.Is(err, errYoungHeadUnlisted) {
					continue
				}
				unlandedCreation = h.creation != nil && errors.Is(err, errYoungHeadUnlisted)
				if !unlandedCreation {
					return 0, time.Time{}, err
				}
			}
		}
		if !earlier && !unlandedCreation {
			if firstRegistration || h.value == nil {
				continue
			}
			record, found, err := s.firstWatermarkRecord(ctx, conn, h)
			if err != nil {
				return 0, time.Time{}, err
			}
			if found && !identityBefore(record.value.Registration.Identity, record.revision, reg.Identity.Origin, revision) &&
				registrationBeforeImage(record.value, record.revision, record.value.Registration, record.revision) &&
				record.value.StatusBefore == listenerwire.CatchupStatusUnknown {
				continue
			}
		}
		position, held, err := s.position(ctx, conn, sid, h.cid)
		if err != nil {
			return 0, time.Time{}, fmt.Errorf("read the position of context %s: %w", h.cid, err)
		}
		if !held || position.MailboxStreamID != reg.Watermark.MailboxStreamID || position.AccountedAt.IsZero() {
			return 0, time.Time{}, nil
		}
		accountedSeq = min(accountedSeq, position.AccountedSeq)
		if position.AccountedAt.Before(at) {
			at = position.AccountedAt
		}
	}
	return accountedSeq, at, nil
}

func registrationBeforeImage(value *listenerwire.CatchupContextHead, physical uint64, reg listenerwire.CatchupHeadRegistration, regPhysical uint64) bool {
	if value == nil || value.Change.Kind != listenerwire.CatchupChangeRegistration || value.Change.ID != reg.ID || value.Registration.ID != reg.ID {
		return false
	}
	revision := contextstate.Revision(reg.Identity, regPhysical)
	return value.Registration.Identity.Origin == reg.Identity.Origin &&
		contextstate.Revision(value.Registration.Identity, physical) == revision &&
		value.Change.Identity.Origin == reg.Identity.Origin &&
		contextstate.Revision(value.Change.Identity, physical) == revision
}

func (s *Service) registrationBefore(ctx context.Context, conn *bus.Client, h head, reg listenerwire.CatchupHeadRegistration, physical uint64) (listenerwire.CatchupContextStatus, bool, error) {
	if registrationBeforeImage(h.value, h.revision, reg, physical) {
		return h.value.StatusBefore, true, nil
	}
	_, subject, err := headSubjects(h.sid, h.cid)
	if err != nil {
		return "", false, err
	}
	epoch, err := s.currentHeadEpoch(ctx, conn)
	if err != nil {
		return "", false, err
	}
	var before listenerwire.CatchupContextStatus
	var recovered bool
	for from := uint64(1); ; {
		record, found, err := s.firstRecordOf(ctx, conn, h, subject, reg.ID, from)
		if errors.Is(err, errNoProgressAnchor) {
			break
		}
		if err != nil {
			return "", false, err
		}
		if !found {
			break
		}
		if registrationBeforeImage(record.value, record.revision, reg, physical) {
			before, recovered = record.value.StatusBefore, true
			break
		}
		from = record.seq + 1
	}
	_, err = s.unchangedEpoch(ctx, ctx, conn, epoch, landing{})
	return before, recovered, err
}

func (s *Service) firstWatermarkRecord(ctx context.Context, conn *bus.Client, h head) (headRecord, bool, error) {
	_, subject, err := headSubjects(h.sid, h.cid)
	if err != nil {
		return headRecord{}, false, err
	}
	epoch, err := s.currentHeadEpoch(ctx, conn)
	if err != nil {
		return headRecord{}, false, err
	}
	for from := uint64(1); ; {
		record, found, err := s.nextRecord(ctx, conn, subject, from, epoch.apiPrefix)
		if err != nil {
			return headRecord{}, false, err
		}
		if !found || record.value != nil {
			_, err := s.unchangedEpoch(ctx, ctx, conn, epoch, landing{})
			return record, found, err
		}
		from = record.seq + 1
	}
}

// identityBefore reports whether id, a registration identity a head key holds at revision physical,
// which a null revision names, is before the identity of origin and revision: under another origin,
// or a lower revision under the same one. A revision of 0, which names no identity, has none before
// it under its origin.
func identityBefore(id listenerwire.CatchupHeadIdentity, physical uint64, origin string, revision uint64) bool {
	return id.Origin != origin || contextstate.Revision(id, physical) < revision
}

// headBefore finds a retained head record before seq under the stream identity it began with.
// A first sequence at or above seq rules out retained records below it; any other miss needs
// positive reads of the subject's end (recordsEnded).
func (s *Service) headBefore(ctx context.Context, conn *bus.Client, h head, seq uint64) (bool, error) {
	_, subject, err := headSubjects(h.sid, h.cid)
	if err != nil {
		return false, err
	}
	status, err := conn.StreamStatus(ctx, bus.Stream, "")
	if err != nil {
		return false, fmt.Errorf("read the source of %s: %w", bus.Stream, err)
	}
	prefix := sourcePrefix(status.Sources)
	for from := uint64(1); from < seq; {
		record, found, err := s.nextRecord(ctx, conn, subject, from, prefix)
		if err != nil {
			return false, err
		}
		if !found {
			// A stale first sequence is never above the true one.
			after, err := conn.StreamStatus(ctx, bus.Stream, "")
			if err != nil {
				return false, fmt.Errorf("read the state of %s after %s read as none from %d: %w", bus.Stream, subject, from, err)
			}
			if after.ID != status.ID {
				return false, fmt.Errorf("%s read as none from %d under %s, after its search began under %s: %w", subject, from, after.ID, status.ID, errGenerationChanged)
			}
			if after.FirstSequence >= seq {
				return false, nil
			}
			return false, s.recordsEnded(ctx, conn, h, status.ID, seq-1, subject, from)
		}
		if record.seq >= seq {
			return false, nil
		}
		if record.value != nil {
			return true, nil
		}
		from = record.seq + 1
	}
	return false, nil
}

// step2 is what step 2 of a follow, an unfollow or a session's own retirement decided before its
// commit: answered, with the answer in commit or the refusal in the error beside it; again, once it
// wrote a confirmation or a witness record, or once a later value replaced the head it read during
// the landing wait, so the attempt reads the head again; or neither, and c is the context to commit
// on, which the commit is conditional on: a registered one, whose class names its resolved pair, or,
// for a session's own retirement, a registered head that carries lost (retirementOverLost).
type step2 struct {
	c        classification
	commit   native.ContextCommitAnswer
	answered bool
	again    bool
}

// changeStep2 decides step 2 of change, a follow, an unfollow or a session's own retirement
// (retirement) of context cid of session sid, on conn, from one read of the head key. A session's
// own retirement over a registered head that carries lost commits on that head
// (retirementOverLost). Any other head that holds no registration decides as unregistered does.
// Otherwise the registration in force resolves first, classified from that read (classifyHead): a
// registered class writes the confirmation or witness record it asks before it answers or writes,
// then decides again; a change found committed answers from that change (committedChange);
// unknown is refused unknown with no position and writes nothing but the landing
// wait's sync and the read fence over the head it classified; unavailable answers unavailable with
// its retry. A read fence that a newer head refused decides again (again).
func (s *Service) changeStep2(ctx context.Context, conn *bus.Client, sid, cid, change string, retirement bool) (step2, error) {
	at := s.now()
	h, err := s.readHead(ctx, conn, sid, cid)
	if err != nil {
		return step2{}, err
	}
	if retirement && h.value != nil && h.value.Lost != "" && h.value.Status == listenerwire.CatchupStatusRegistered {
		return s.retirementOverLost(ctx, conn, h, change)
	}
	if !h.registered() {
		commit, err := s.unregistered(ctx, conn, h, change, retirement)
		if errors.Is(err, errHeadMoved) {
			return step2{again: true}, nil
		}
		return step2{commit: commit, answered: true}, err
	}
	c, stale, err := s.classifyHead(ctx, conn, h, at, landingStep2)
	if err != nil || stale {
		return step2{again: stale}, err
	}
	if c.class.Kind == ClassUnavailable {
		return step2{answered: true}, s.withheld(ctx, conn, c, change)
	}
	if c.class.Confirms() {
		if err := s.settle(ctx, conn, c); err != nil && !errors.Is(err, errHeadMoved) {
			return step2{}, err
		}
		return step2{again: true}, nil
	}
	var resolved *native.ContextRetirementPair
	if c.class.Kind == ClassRegistered {
		resolved = &c.class.Pair
	}
	commit, found, err := s.committedChange(ctx, conn, c.head, change, resolved)
	if err = s.fencedUnknown(ctx, conn, c.head, err); errors.Is(err, errHeadMoved) {
		return step2{again: true}, nil
	} else if err != nil || found {
		return step2{commit: commit, answered: true}, err
	}
	if c.class.Kind == ClassUnknown {
		if err := s.readFence(ctx, conn, c.head, unknownCause(ctx)); errors.Is(err, errHeadMoved) {
			return step2{again: true}, nil
		} else if err != nil {
			return step2{}, err
		}
		return step2{answered: true}, refusedWith(listenerwire.CatchupRefusalUnknown)
	}
	if c.class.Kind == ClassRegistered {
		return step2{c: c}, nil
	}
	return step2{answered: true}, s.withheld(ctx, conn, c, change)
}

// retirementOverLost is step 2 of change, a session's own retirement of h's context, whose head
// carries lost over a registration: once h has landed, a change found committed answers from that
// change (committedChange), and otherwise c is h to commit on, classified as a lost head is, with no
// resolved pair. No reader confirms or witnesses a lost head's registration, so it writes neither,
// and its commit keeps lost, as an owner's retirement does.
func (s *Service) retirementOverLost(ctx context.Context, conn *bus.Client, h head, change string) (step2, error) {
	landed, err := s.awaitLanding(ctx, conn, h, landingStep2)
	if err != nil || landed.stale {
		return step2{again: landed.stale}, err
	}
	h.anchor = landed.anchor
	h.minNotificationSeq = max(h.minNotificationSeq, landed.last)
	commit, found, err := s.committedChange(ctx, conn, h, change, nil)
	if err = s.fencedUnknown(ctx, conn, h, err); errors.Is(err, errHeadMoved) {
		return step2{again: true}, nil
	} else if err != nil || found {
		return step2{commit: commit, answered: true}, err
	}
	return step2{c: classification{head: h, landed: landed, class: Class{Kind: ClassUnknown, Row: 2}}}, nil
}

func (s *Service) changeTopics(ctx context.Context, sid, cid string, kind listenerwire.CatchupContextChangeKind, change string, topics []string, followedOnly bool) (native.ContextCommitAnswer, error) {
	return s.changeTopicsOn(ctx, s.pinned, sid, cid, kind, change, topics, followedOnly)
}

func (s *Service) changeTopicsOn(ctx context.Context, pinned func() (*bus.Client, error), sid, cid string, kind listenerwire.CatchupContextChangeKind, change string, topics []string, followedOnly bool) (native.ContextCommitAnswer, error) {
	ctx, budgetRequest, ownsBudget := s.beginContextBudgetRequest(ctx, sid, cid)
	if ownsBudget {
		defer func() { budgetRequest.finish(time.Now()) }()
	}
	conn, err := pinned()
	if err != nil {
		return native.ContextCommitAnswer{}, err
	}
	if err := s.refuseContextHold(ctx, conn, sid, cid); err != nil {
		return native.ContextCommitAnswer{}, err
	}
	digests, err := topicDigests(topics)
	if err != nil {
		return native.ContextCommitAnswer{}, err
	}
	var selectedDigests []string
	if followedOnly {
		selectedDigests = make([]string, 0, len(digests))
	}
	h, err := s.readHead(ctx, conn, sid, cid)
	if err != nil {
		return native.ContextCommitAnswer{}, err
	}
	if !h.registered() {
		commit, err := s.unregistered(ctx, conn, h, change, false)
		if !errors.Is(err, errHeadMoved) {
			return commit, err
		}
		if h, err = s.readHead(ctx, conn, sid, cid); err != nil {
			return native.ContextCommitAnswer{}, err
		}
	}
	if kind == listenerwire.CatchupChangeFollow {
		units, err := contextTopicUnits(sid, cid, topics)
		if err != nil {
			return native.ContextCommitAnswer{}, err
		}
		for h.registered() && len(followsAfter(kind, h.value.Follows, digests)) <= listenerwire.CatchupTopicsMax {
			err := s.chargeContextStores(ctx, conn, sid, cid, units)
			if err == nil {
				err = s.storeTexts(ctx, conn, sid, cid, topics, h.revision, false)
			}
			err = s.answerNoLiveHead(ctx, conn, err)
			if err == nil {
				break
			}
			if !errors.Is(err, errHeadMoved) {
				return native.ContextCommitAnswer{}, err
			}
			if h, err = s.readHead(ctx, conn, sid, cid); err != nil {
				return native.ContextCommitAnswer{}, err
			}
		}
	}
	for {
		conn, err := pinned()
		if err != nil {
			return native.ContextCommitAnswer{}, err
		}
		decided, err := s.changeStep2(ctx, conn, sid, cid, change, false)
		if err != nil || decided.answered {
			return decided.commit, err
		}
		if decided.again {
			continue
		}
		h := decided.c.head
		before := h.value.Follows
		selected := digests
		if followedOnly {
			selected = selectedDigests[:0]
			for _, digest := range digests {
				if slices.Contains(before, digest) {
					selected = append(selected, digest)
				}
			}
			if len(selected) == 0 {
				if err := s.readFence(ctx, conn, h, readFenceDispatchRemoval); errors.Is(err, errHeadMoved) {
					continue
				} else if err != nil {
					return native.ContextCommitAnswer{}, err
				}
				return native.ContextCommitAnswer{}, errNoRemoval
			}
		}
		after := followsAfter(kind, before, selected)
		if len(after) > listenerwire.CatchupTopicsMax {
			return native.ContextCommitAnswer{}, contextRule(native.ContextRefusalTooManyTopics)
		}
		if kind == listenerwire.CatchupChangeFollow {
			err = s.storeTexts(ctx, conn, sid, cid, topics, h.revision, true)
		} else {
			err = s.refreshTexts(ctx, conn, sid, cid, selected, h.revision)
		}
		if err = s.answerNoLiveHead(ctx, conn, err); errors.Is(err, errHeadMoved) {
			continue
		}
		if err != nil {
			return native.ContextCommitAnswer{}, err
		}
		value := h.kept()
		value.StatusBefore, value.Follows = value.Status, after
		value.Change = listenerwire.CatchupHeadChange{ID: change, Identity: listenerwire.CatchupHeadIdentity{Origin: decided.c.landed.origin}, Kind: kind, Topics: touches(before, after, selected)}
		value.Retirement, value.Collect = nil, nil
		if commit, done, err := s.commitChange(ctx, conn, h, value, writeOrdinary, &decided.c.class.Pair); err != nil || done {
			return commit, err
		}
	}
}

// followsAfter is the digests a context that follows before follows after a change of kind that
// names digests, in bytewise order.
func followsAfter(kind listenerwire.CatchupContextChangeKind, before, digests []string) []string {
	if kind == listenerwire.CatchupChangeFollow {
		return slices.Compact(slices.Sorted(slices.Values(append(slices.Clone(before), digests...))))
	}
	return slices.DeleteFunc(slices.Clone(before), func(digest string) bool { return slices.Contains(digests, digest) })
}

// commitChange writes value, the commit of a change on h, as class, on conn, the attempt's pinned
// connection, and answers its commit answer once its record has landed: under resolved, the
// registration's resolved pair, or, where step 2 resolved none, under the pair the resolver gives the
// registration the commit repeats (foundAnswer), whose unknown, once its read fence over the commit
// is acknowledged (fencedUnknown), or unavailable is the answer. done is false when the caller
// decides again: another write came first, the write's answer was lost, a later value landed over
// it, or a newer head refused that fence, in each of which the next step 2 finds the change where it
// committed. A write whose connection has ended sent nothing, and ends the attempt with its error,
// as does an ordinary write the full bucket refused (fullBucket).
func (s *Service) commitChange(ctx context.Context, conn *bus.Client, h head, value listenerwire.CatchupContextHead, class writeClass, resolved *native.ContextRetirementPair) (native.ContextCommitAnswer, bool, error) {
	_, subject, err := headSubjects(h.sid, h.cid)
	if err != nil {
		return native.ContextCommitAnswer{}, false, err
	}
	s.hooks.recordWrites(ctx, subject)
	revision, err := s.writeHead(ctx, conn, h, value, class)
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
	committed.revision, committed.value, committed.body = revision, &value, nil
	landed, err := s.awaitLanding(ctx, conn, committed, landingStep2)
	if err != nil || landed.stale || landed.seq == 0 {
		return native.ContextCommitAnswer{}, false, err
	}
	if resolved == nil {
		commit, err := s.foundAnswer(ctx, conn, committed, value.Change.ID, landed.seq, value.Registration)
		if err = s.fencedUnknown(ctx, conn, committed, err); errors.Is(err, errHeadMoved) {
			return native.ContextCommitAnswer{}, false, nil
		}
		return commit, true, err
	}
	return commitAnswer(value.Change.ID, landed.seq, *resolved, value.Registration.Watermark), true, nil
}

// committedChange is the commit answer of change when h's context committed it, at its own record,
// the first record of it from the stream's first sequence on (ownRecordOf): never h's own landing,
// which after a restore of ENVOY_NOTIFICATIONS can be a later copy that the new epoch's source lands
// again. When h's newest change is that commit, its pair is resolved where step 2 resolved h's
// registration to one and otherwise the pair the resolver gives h's registration; else it is the
// pair the resolver gives the registration the own record repeats (foundAnswer), whose unknown or
// unavailable is the answer, found. A change whose own record
// the stream no longer holds is found nowhere, and is applied again against the head in force.
func (s *Service) committedChange(ctx context.Context, conn *bus.Client, h head, change string, resolved *native.ContextRetirementPair) (native.ContextCommitAnswer, bool, error) {
	_, subject, err := headSubjects(h.sid, h.cid)
	if err != nil {
		return native.ContextCommitAnswer{}, false, err
	}
	record, found, err := s.ownRecordOf(ctx, conn, h, subject, change, 1)
	if err != nil || !found {
		return native.ContextCommitAnswer{}, false, err
	}
	if h.value != nil && commitOf(h.value.Change.Identity, h.revision) == commitOf(record.value.Change.Identity, record.revision) {
		if resolved != nil {
			return commitAnswer(change, record.seq, *resolved, h.value.Registration.Watermark), true, nil
		}
		commit, err := s.foundAnswer(ctx, conn, h, change, record.seq, h.value.Registration)
		return commit, true, err
	}
	commit, err := s.foundAnswer(ctx, conn, h, change, record.seq, record.value.Registration)
	return commit, true, err
}

// unregistered decides a change of h's context, whose head holds no registration in force, with no
// write and no sync but the read fence an unknown answer needs: a change whose own record the head
// subject holds (ownRecordOf) has landed and is answered at once; one found only in h's newest
// change has committed and is answered once h has landed. A session's own retirement (retirement)
// that meets a retirement with no lost member is answered that retirement's commit answer once it
// has landed. Each answer names the pair the resolver gives the registration the change repeats
// (foundAnswer), or its unknown or unavailable. Every other change is refused, unknown or retired
// (unregisteredAnswer), naming no position. A read fence that a newer head refused is errHeadMoved,
// and the caller reads the head again.
// The lookup takes the head subject as its leader holds it: every change before h landed before h
// was written, so a subject that holds no message holds none of them, and needs no sync to prove
// it where no source progress is known to check that end against (errNoProgressAnchor), as once
// every record of the bucket's source has aged out.
func (s *Service) unregistered(ctx context.Context, conn *bus.Client, h head, change string, retirement bool) (native.ContextCommitAnswer, error) {
	_, subject, err := headSubjects(h.sid, h.cid)
	if err != nil {
		return native.ContextCommitAnswer{}, err
	}
	record, found, err := s.ownRecordOf(ctx, conn, h, subject, change, 1)
	if errors.Is(err, errNoProgressAnchor) {
		found, err = false, nil
	}
	if err != nil {
		return native.ContextCommitAnswer{}, err
	}
	if found {
		commit, err := s.foundAnswer(ctx, conn, h, change, record.seq, record.value.Registration)
		return commit, s.fencedUnknown(ctx, conn, h, err)
	}
	inForce := retirement && h.retiredHead()
	if h.change() != change && !inForce {
		return native.ContextCommitAnswer{}, s.unregisteredAnswer(ctx, conn, h)
	}
	landed, err := s.awaitLanding(ctx, conn, h, landingStep2)
	if err != nil {
		return native.ContextCommitAnswer{}, err
	}
	if landed.stale {
		return native.ContextCommitAnswer{}, refusedWith(listenerwire.CatchupRefusalUnavailable)
	}
	h.anchor = landed.anchor
	h.minNotificationSeq = max(h.minNotificationSeq, landed.last)
	position, err := s.changePosition(ctx, conn, h)
	if err != nil {
		return native.ContextCommitAnswer{}, err
	}
	if position == 0 {
		return native.ContextCommitAnswer{}, s.unregisteredAnswer(ctx, conn, h)
	}
	commit, err := s.foundAnswer(ctx, conn, h, change, position, h.value.Registration)
	return commit, s.fencedUnknown(ctx, conn, h, err)
}

// unregisteredAnswer is h.unregisteredRefusal for a reader that answers it: an unknown refusal
// only after the read fence over h, whose refusal is errHeadMoved.
func (s *Service) unregisteredAnswer(ctx context.Context, conn *bus.Client, h head) error {
	if !h.retiredHead() {
		if err := s.readFence(ctx, conn, h, unknownCause(ctx)); err != nil {
			return err
		}
	}
	return h.unregisteredRefusal()
}

// fencedUnknown is err once the read fence over h is acknowledged where err is the unknown refusal
// that the resolver gave a found change's registration (foundPair), which a reader answers from h;
// the fence's own error where it is not, errHeadMoved for a newer head; and err as it is otherwise.
func (s *Service) fencedUnknown(ctx context.Context, conn *bus.Client, h head, err error) error {
	var refused *refusedError
	if !errors.As(err, &refused) || refused.refusal.Code != listenerwire.CatchupRefusalUnknown {
		return err
	}
	if fenced := s.readFence(ctx, conn, h, unknownCause(ctx)); fenced != nil {
		return fenced
	}
	return err
}

// retire commits change, the session's own retirement of context cid of session sid, and answers
// its commit answer. It stores nothing in step 1 and decides at step 2's read, so its uncontended
// path is one read of the head key, from which it classifies, the evidence read's read of it again,
// and one conditional write of its commit, beside the waits for the landing of the head it read and
// of its own record; it touches no subject the context follows and makes no consumer. Its step 2 is
// changeStep2's, so it confirms an unconfirmed registration that its own record resolves before it
// commits, and is refused unknown over one that resolves unknown. Over a registered head that
// carries lost it commits a retirement that keeps lost and confirms and witnesses nothing, and its
// answer names the pair the resolver gives the registration the commit repeats. The commit is a
// settling write. Each turn of its loop is an attempt on the pinned connection standing at the
// turn's start.
func (s *Service) retire(ctx context.Context, sid, cid, change string) (native.ContextCommitAnswer, error) {
	for {
		conn, err := s.pinned()
		if err != nil {
			return native.ContextCommitAnswer{}, err
		}
		decided, err := s.changeStep2(ctx, conn, sid, cid, change, true)
		if err != nil || decided.answered {
			return decided.commit, err
		}
		if decided.again {
			continue
		}
		h := decided.c.head
		value := h.kept()
		value.Status, value.StatusBefore = listenerwire.CatchupStatusRetired, value.Status
		value.Change = listenerwire.CatchupHeadChange{ID: change, Identity: listenerwire.CatchupHeadIdentity{Origin: decided.c.landed.origin}, Kind: listenerwire.CatchupChangeRetirement, Topics: []listenerwire.CatchupHeadTouch{}}
		value.Retirement, value.Collect = nil, nil
		var resolved *native.ContextRetirementPair
		if decided.c.class.Kind == ClassRegistered {
			resolved = &decided.c.class.Pair
		}
		if commit, done, err := s.commitChange(ctx, conn, h, value, writeSettling, resolved); err != nil || done {
			return commit, err
		}
	}
}
