package catchup

import (
	"context"
	"errors"
	"fmt"
	"math"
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

// retired is a read's refusal of a context whose head in force is a retirement whose record landed
// at seq.
func retired(seq uint64) error {
	return &refusedError{&listenerwire.CatchupRefusal{Code: listenerwire.CatchupRefusalRetired, RetirementSeq: &seq}}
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
		switch err := s.settle(ctx, conn, c); {
		case err == nil:
			return c, nil
		case !errors.Is(err, errHeadMoved):
			return classification{}, err
		}
	}
}

// changePosition is where h's newest change took effect on its head subject: the change's own record,
// the first record of it from the registration in force's position on (ownRecordOf), 0 when the
// stream holds none of it. h's own landing is no answer: after a restore of ENVOY_NOTIFICATIONS the
// new epoch's source lands h again, later than the first copy that the stream still holds.
func (s *Service) changePosition(ctx context.Context, conn *bus.Client, h head) (uint64, error) {
	_, subject, err := headSubjects(h.sid, h.cid)
	if err != nil {
		return 0, err
	}
	record, found, err := s.ownRecordOf(ctx, conn, h, subject, h.value.Change.ID, recordSearchStart(h))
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

// settle writes the record c's registered class asks before its reader acts on it: an unconfirmed
// registration's confirmation at the resolved pair, which is its witness too; else the witness
// record of the resolved pair. A write another came before, or whose answer did not come, is
// errHeadMoved: the reader classifies again, and finds the write where it landed.
func (s *Service) settle(ctx context.Context, conn *bus.Client, c classification) error {
	var err error
	if c.head.confirmed() {
		_, err = s.writeWitness(ctx, conn, c.head, c.class.Pair)
	} else {
		_, err = s.confirmAt(ctx, conn, c.head, c.class.Pair)
	}
	if errors.Is(err, bus.ErrUnacknowledged) {
		return errHeadMoved
	}
	return err
}

// ensureKey stores value under key, a topic text, authority part or staged part of context cid of
// session sid, under the head at headRevision, the revision the caller's step read (0 for one that
// read none), while the key holds no value, and stores a value older than textRestoreAge again with
// its own bytes, each by the fenced store (storeFenced). A key that holds a value is not written
// over with another: a text proves itself by its key's digest, and an authority part was stored only
// with bytes that hash to the context.
func (s *Service) ensureKey(ctx context.Context, conn *bus.Client, sid, cid, key string, value []byte, headRevision uint64) error {
	return s.storeFenced(ctx, conn, sid, cid, key, value, textRestoreAge, headRevision)
}

// storeTexts stores the text of each of topics of context cid of session sid under the head at
// headRevision (ensureKey).
func (s *Service) storeTexts(ctx context.Context, conn *bus.Client, sid, cid string, topics []string, headRevision uint64) error {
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
		if err := s.ensureKey(ctx, conn, sid, cid, key, text, headRevision); err != nil {
			return err
		}
	}
	return nil
}

// refreshTexts stores again, with its own bytes, the text of each topic of digests that context cid
// of session sid holds older than textRestoreAge, under the head at headRevision, and stores no text
// it does not hold (storeFenced). A change refreshes each text it touches before it commits, a topic
// it stops following included: the collector keeps a text a commit of the last 72 hours touched, and
// judges it by its age.
func (s *Service) refreshTexts(ctx context.Context, conn *bus.Client, sid, cid string, digests []string, headRevision uint64) error {
	for _, digest := range digests {
		key, err := native.ContextTopicKey(sid, cid, digest)
		if err != nil {
			return err
		}
		if err := s.storeFenced(ctx, conn, sid, cid, key, nil, textRestoreAge, headRevision); err != nil {
			return err
		}
	}
	return nil
}

// storeAuthority stores each authority part of context cid of session sid of scope, readOnly and
// projects under the head at headRevision (ensureKey), which hash to cid since the endpoint checked
// them, and answers their number.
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
// classifies again. A registered context takes the registered rules: a registration equal to the
// one in force commits nothing and is answered with the resolved pair, the captured triple and the
// change id in force. An unknown or retired context answers its challenge and stores nothing,
// unless acknowledges binds the state that challenge binds (classification.accepts); an
// unavailable one answers unavailable.
//
// A registration that may commit runs step 1, its topic texts, the texts of the topics it stops
// following stored again where they are old (refreshTexts) and its authority parts, and the next
// attempt classifies again on the read its commit is conditional on, so no class read before step 1
// decides a commit. An acknowledged registration over a key that holds no value stores nothing in
// step 1: in one attempt, with no second classification, it writes the creation record conditional
// on the binding's revision, then those stores under it, then the commit conditional on that
// record's revision. A key store that finds no head ends the attempt. The session's other
// registered contexts are counted up to the bucket stream's last sequence G, read after every
// confirmation and collection the count needs, and a new slot at Settings.ContextCap is refused
// too_many_contexts. The commit is one append conditional on G and on the head's revision, so a
// write of any head of the session after the count refuses it, and a refused conditional write
// ends the attempt: two registrations racing for the last slot, on one replica or two, cannot both
// take it. An activation looks again, once it has read G, for an activation of its transfer in the
// session's heads (activationRecorded), and one it finds ends the attempt, so two contexts cannot
// both activate one transfer: the next attempt's gate finds the activation and the registration is
// ordinary. Step 1 runs again when the topics it stores differ from those it stored, as an
// ordinary registration's after an activation's. The next attempt classifies again, so an
// acknowledged registration whose creation record stands when its commit is refused answers that
// record's challenge. It answers once its record has landed and its confirmation names that
// position; a commit whose connection has ended answers unavailable, and one whose answer was lost
// is read back by the next attempt.
func (s *Service) register(ctx context.Context, sid, cid string, request listenerwire.CatchupRegisterRequest, manifest *native.ContextManifest) (listenerwire.CatchupRegisterResult, error) {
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
		if gate.moved {
			if activated, err = s.admitTransfer(ctx, conn, sid, gate.transferID); err != nil {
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
			return s.registrationResult(ctx, conn, sid, cid, request.Change, resolved, reg)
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
		if !replacing && activated == nil && slices.Equal(h.value.Registration.Accepted, accepted) {
			return s.registrationResult(ctx, conn, sid, cid, h.value.Registration.ID, c.class.Pair, h.value.Registration)
		}
		if !read {
			if request, err = s.manifestRequest(ctx, conn, sid, cid, request, *manifest); err != nil {
				return listenerwire.CatchupRegisterResult{}, err
			}
			read = true
		}
		topics := slices.Compact(slices.Sorted(slices.Values(request.Topics)))
		if activated != nil {
			topics = activated.followed
		}
		empty := h.value == nil && h.creation == nil
		if stored && !slices.Equal(storedTopics, topics) {
			stored = false
		}
		if !stored && !(replacing && empty) {
			parts, err = s.storeRegistration(ctx, conn, h, request, topics, accepted)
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
			parts, err = s.storeRegistration(ctx, conn, h, request, topics, accepted)
			if errors.Is(err, errNoLiveHead) || errors.Is(err, errHeadMoved) {
				continue
			}
			if err != nil {
				return listenerwire.CatchupRegisterResult{}, err
			}
			stored, storedTopics = true, topics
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
		if activated != nil {
			// An activation another context committed after this attempt's gate read the heads
			// is at or below G, so the commit, conditional on G, would not refuse it.
			recorded, err := s.activationRecorded(ctx, conn, sid, activated.transfer.ID)
			if err != nil {
				return listenerwire.CatchupRegisterResult{}, err
			}
			if recorded {
				continue
			}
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
		return s.registrationResult(ctx, conn, sid, cid, request.Change, resolved, confirmed.value.Registration)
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

// storeRegistration is a registration's step 1 under h: the text of each of topics, the text of
// each topic h follows that accepted leaves out stored again where it is old (refreshTexts), and
// each authority part of request's scope (storeAuthority), whose number it answers, each fenced on
// h's revision.
func (s *Service) storeRegistration(ctx context.Context, conn *bus.Client, h head, request listenerwire.CatchupRegisterRequest, topics, accepted []string) (uint64, error) {
	if err := s.storeTexts(ctx, conn, h.sid, h.cid, topics, h.revision); err != nil {
		return 0, err
	}
	if h.value != nil {
		dropped := slices.DeleteFunc(slices.Clone(h.value.Follows), func(digest string) bool { return slices.Contains(accepted, digest) })
		if err := s.refreshTexts(ctx, conn, h.sid, h.cid, dropped, h.revision); err != nil {
			return 0, err
		}
	}
	return s.storeAuthority(ctx, conn, h.sid, h.cid, request.Scope, request.ReadOnly, request.Projects, h.revision)
}

// createHead stores the creation record in h's key, which holds no value, through the guard
// (createIfAbsent): at 0 or at the delete marker's revision the leader reads, and answers the head
// it then holds. It is an ordinary write, which the full bucket's refusal answers unavailable
// (fullBucket). A count of the session's registered contexts at the cap first refuses the
// registration, so a registration that cannot take a slot writes nothing. A value the guard finds,
// a write refused or one whose acknowledgement does not come within recordAttemptWait is
// errHeadMoved: the caller reads the key again. A key whose record the leader cannot read is
// bus.ErrUnreadableSubject, and stores nothing.
func (s *Service) createHead(ctx context.Context, conn *bus.Client, h head) (head, error) {
	others, err := s.registeredElsewhere(ctx, conn, h.sid, h.cid, math.MaxUint64)
	if err != nil {
		return head{}, err
	}
	if others >= s.settings.ContextCap {
		return head{}, contextRule(native.ContextRefusalTooManyContexts)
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
		attempt, cancel := context.WithTimeout(ctx, recordAttemptWait)
		defer cancel()
		return conn.UpdateKey(attempt, native.ContextRecordsBucket, key, body, expected)
	})
	if errors.Is(err, bus.ErrSubjectExists) || errors.Is(err, bus.ErrWrongLastSequence) || errors.Is(err, bus.ErrUnacknowledged) {
		return head{}, errHeadMoved
	}
	if err != nil {
		return head{}, s.fullBucket(fmt.Errorf("store the creation record of %s: %w", key, err))
	}
	h.revision, h.marker, h.creation, h.value, h.body = revision, false, &creation, nil, body
	return h, nil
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
		landed, err := s.awaitLanding(ctx, conn, h, landingStep2)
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
			seq, err := s.changePosition(ctx, conn, h)
			if err != nil {
				return nil, err
			}
			if seq != 0 {
				continue
			}
			if err := s.collectContext(ctx, conn, h); err != nil {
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
			Watermark: listenerwire.CatchupHeadWatermark{MailboxStreamID: pair.identity, ContextWatermark: native.ContextWatermark{Seq: pair.tail, At: pair.at}},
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
// revision and on G, the bucket stream's last sequence read before the count, as an ordinary write.
func (s *Service) appendRegistration(ctx context.Context, conn *bus.Client, h head, value listenerwire.CatchupContextHead, g uint64) (uint64, error) {
	return s.writeHead(ctx, conn, h, value, writeOrdinary, &g)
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
	landed, err := s.awaitLanded(wait, func(read context.Context) (bool, error) {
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
// records have left; else the first record of change on the head subject with the position its
// confirmation names, which a later registration replaced since.
func (s *Service) registrationOfChange(ctx context.Context, conn *bus.Client, h head, subject, change string) (listenerwire.CatchupHeadRegistration, bool, error) {
	if h.value != nil && h.value.Registration.ID == change {
		return h.value.Registration, true, nil
	}
	record, found, err := s.firstRecordOf(ctx, conn, h, subject, change, 1)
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
// today, the transfer reg activated, and the first watermark (firstWatermark). A retry of a
// registration so returns the triple its descriptor holds.
func (s *Service) registrationResult(ctx context.Context, conn *bus.Client, sid, cid, change string, resolved native.ContextRetirementPair, reg listenerwire.CatchupHeadRegistration) (listenerwire.CatchupRegisterResult, error) {
	accountedSeq, accountedAt, err := s.firstWatermark(ctx, conn, sid, cid, resolved.Seq, reg)
	if err != nil {
		return listenerwire.CatchupRegisterResult{}, err
	}
	return listenerwire.CatchupRegisterResult{
		Commit:          commitAnswer(change, resolved.Seq, resolved, reg.Watermark),
		MailboxStreamID: reg.Watermark.MailboxStreamID,
		AccountedSeq:    accountedSeq,
		AccountedAt:     accountedAt,
		Transfer:        reg.Transfer,
	}, nil
}

// firstWatermark is the first watermark of reg, a registration of context cid of session sid whose
// resolved pair's sequence is seq: the lowest accounted_seq and the oldest accounted_at over reg's
// captured triple and the watermark of each earlier context of the session, read from each one's
// position key, each under the mailbox identity reg's triple was captured under. A context is
// earlier when its head key holds a registration identity before reg's, a lower revision under
// reg's origin or any revision under another origin, which only lowers the first watermark, so a
// context whose records expired still counts; or when its head subject holds a head record stored
// before seq, the context's own earlier registration included. When one of them has none under that
// identity, whose numeric tails are not comparable with reg's, the first watermark is accounted_seq
// 0 with no accounted_at, which the first read takes as expired. So is an activation's under
// floor_unknown, whose start is a retained start that mail before it may have expired from, so its
// first read reports one retention gap before its first copy.
func (s *Service) firstWatermark(ctx context.Context, conn *bus.Client, sid, cid string, seq uint64, reg listenerwire.CatchupHeadRegistration) (uint64, time.Time, error) {
	if reg.Transfer != nil && reg.Transfer.FloorUnknown {
		return 0, time.Time{}, nil
	}
	heads, err := s.sessionHeads(ctx, conn, sid, math.MaxUint64)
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
	for _, h := range heads {
		earlier := h.cid != cid && h.value != nil && identityBefore(h.value.Registration.Identity, h.revision, reg.Identity.Origin, revision)
		if !earlier {
			if earlier, err = s.headBefore(ctx, conn, h, seq); err != nil {
				return 0, time.Time{}, err
			}
		}
		if !earlier {
			continue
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

// identityBefore reports whether id, a registration identity a head key holds at revision physical,
// which a null revision names, is before the identity of origin and revision: under another origin,
// or a lower revision under the same one. A revision of 0, which names no identity, has none before
// it under its origin.
func identityBefore(id listenerwire.CatchupHeadIdentity, physical uint64, origin string, revision uint64) bool {
	return id.Origin != origin || contextstate.Revision(id, physical) < revision
}

// headBefore reports whether h's head subject holds a head record, no creation record or marker,
// stored before seq. A read that answers "no message" below seq proves no such record absent, so it
// fails unless the stream's first sequence, read after the miss, is at or above seq, or scanEnded
// proves the subject holds no message from the miss through seq-1.
func (s *Service) headBefore(ctx context.Context, conn *bus.Client, h head, seq uint64) (bool, error) {
	_, subject, err := headSubjects(h.sid, h.cid)
	if err != nil {
		return false, err
	}
	prefix, err := notificationsSourcePrefix(ctx, conn)
	if err != nil {
		return false, err
	}
	for from := uint64(1); from < seq; {
		record, found, err := s.nextRecord(ctx, conn, subject, from, prefix)
		if err != nil {
			return false, err
		}
		if !found {
			// A stale first sequence is never above the true one.
			status, err := conn.StreamStatus(ctx, bus.Stream, "")
			if err != nil {
				return false, fmt.Errorf("read the state of %s after %s read as none from %d: %w", bus.Stream, subject, from, err)
			}
			if status.FirstSequence >= seq {
				return false, nil
			}
			if err := scanEnded(ctx, conn, bus.Stream, subject, from, seq-1); err != nil {
				return false, fmt.Errorf("%s read as none from %d, below %d and at or above the first sequence %d of %s: %w", subject, from, seq, status.FirstSequence, bus.Stream, err)
			}
			return false, nil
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
// change found committed answers from that change (committedChange); a registered class writes the
// confirmation or witness record it asks before the change writes, and commits on the head it
// classified; unknown is refused unknown with no position and writes nothing but the landing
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
		// A retirement answers retired only over a registration resolved to a pair by the
		// resolver's first four rows, so a session's own retirement over one that resolves unknown
		// is refused unknown and confirms nothing.
		if err := s.readFence(ctx, conn, c.head, unknownCause(ctx)); errors.Is(err, errHeadMoved) {
			return step2{again: true}, nil
		} else if err != nil {
			return step2{}, err
		}
		return step2{answered: true}, refusedWith(listenerwire.CatchupRefusalUnknown)
	}
	switch c.class.Kind {
	case ClassRegistered:
		if !c.class.Confirms() {
			return step2{c: c}, nil
		}
		if err := s.settle(ctx, conn, c); err != nil && !errors.Is(err, errHeadMoved) {
			return step2{}, err
		}
		return step2{again: true}, nil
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
	commit, found, err := s.committedChange(ctx, conn, h, change, nil)
	if err = s.fencedUnknown(ctx, conn, h, err); errors.Is(err, errHeadMoved) {
		return step2{again: true}, nil
	} else if err != nil || found {
		return step2{commit: commit, answered: true}, err
	}
	return step2{c: classification{head: h, landed: landed, class: Class{Kind: ClassUnknown, Row: 2}}}, nil
}

// changeTopics commits change, a follow or an unfollow of topics by context cid of session sid,
// and answers its commit answer. The first read of the head comes before step 1, so a change of a
// context with no registration stores nothing (unregistered). A follow then stores each topic's
// text (step 1) under that read's head unless the follows after it on that read pass
// listenerwire.CatchupTopicsMax, so a follow past the limit stores no text; a head moved since that
// read leaves the texts to step 2. Step 2 (changeStep2) resolves the registration in force and
// decides on the revision it classified: a change whose follows after it pass
// listenerwire.CatchupTopicsMax is refused too_many_topics before it stores anything; any other
// stores again each text the change touches whose key is older than textRestoreAge, under that
// revision (storeTexts, refreshTexts), and writes the commit: the head in force with the follows
// after the change, each touched topic with whether the context follows it after and followed it
// just before. A store refused because the head moved, or a commit another write came before,
// decides again. The first read and step 1 are one attempt, and each turn of step 2 another, each
// on the pinned connection standing at its start.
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
		commit, err := s.unregistered(ctx, conn, h, change, false)
		if !errors.Is(err, errHeadMoved) {
			return commit, err
		}
	} else if kind == listenerwire.CatchupChangeFollow && len(followsAfter(kind, h.value.Follows, digests)) <= listenerwire.CatchupTopicsMax {
		if err := s.answerNoLiveHead(ctx, conn, s.storeTexts(ctx, conn, sid, cid, topics, h.revision)); err != nil && !errors.Is(err, errHeadMoved) {
			return native.ContextCommitAnswer{}, err
		}
	}
	for {
		conn, err := s.pinned()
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
		after := followsAfter(kind, before, digests)
		if len(after) > listenerwire.CatchupTopicsMax {
			return native.ContextCommitAnswer{}, contextRule(native.ContextRefusalTooManyTopics)
		}
		if kind == listenerwire.CatchupChangeFollow {
			err = s.storeTexts(ctx, conn, sid, cid, topics, h.revision)
		} else {
			err = s.refreshTexts(ctx, conn, sid, cid, digests, h.revision)
		}
		if err = s.answerNoLiveHead(ctx, conn, err); errors.Is(err, errHeadMoved) {
			continue
		}
		if err != nil {
			return native.ContextCommitAnswer{}, err
		}
		value := h.kept()
		value.StatusBefore, value.Follows = value.Status, after
		value.Change = listenerwire.CatchupHeadChange{ID: change, Identity: listenerwire.CatchupHeadIdentity{Origin: decided.c.landed.origin}, Kind: kind, Topics: touches(before, after, digests)}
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
	revision, err := s.writeHead(ctx, conn, h, value, class, nil)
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
// again. Its pair is the registration's resolved pair where step 2 resolved h's registration to one
// and h is the change's commit, else the pair the resolver gives the registration the own record
// repeats (foundAnswer), whose unknown or unavailable is the answer, found. A change whose own record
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
	if resolved != nil && h.change() == change && contextstate.OwnRecord(h.value, h.revision) {
		return commitAnswer(change, record.seq, *resolved, h.value.Registration.Watermark), true, nil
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
