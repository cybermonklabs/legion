package catchup

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// The transfer gate of a registration: before it admits a native session's registration, the
// service reads the session's verified transition history (ProfileHistory) and, for a moved
// session, its transfer key in envoy_transfers (native.DecodeTransfer) and, for an activation, the
// transfer's topic keys (native.TransferTopicKeySubject), and answers by the parent design's
// "Cohorts and rollback".

// The names of the two admission profiles of the transition contract: legacy, the baseline of
// today's listener path, and native.
const (
	ProfileLegacy = "legacy"
	ProfileNative = "native"
)

// Profile is an admission profile, by its name and version.
type Profile struct {
	Name    string
	Version string
}

// Transition is one transition of the verified transition chain that holds a session: its target
// profile, its reason, its place in the chain, its digest link and its commit time.
type Transition struct {
	Target      Profile
	Reason      string
	Place       uint64
	Digest      string
	CommittedAt time.Time
}

// ProfileReading is what a ProfileHistory answers for a session, all under one verified head of
// the chain: the newest transition that holds the session, or none; the verified baseline
// profile, the session's profile when no transition holds it; and the newest transition from
// legacy to native that holds the session, with its reason, or none.
type ProfileReading struct {
	// Head is the identity of the verified head the reading was taken under.
	Head string
	// Newest is the newest transition that holds the session, nil when none does.
	Newest *Transition
	// Baseline is the profile the verified history establishes for a session no transition holds.
	Baseline Profile
	// NewestMove is the newest transition from legacy to native that holds the session, nil when
	// none does: a session created native and never moved has none.
	NewestMove *Transition
}

// Profile is the session's verified current profile: the newest transition's target, or the
// baseline when no transition holds the session.
func (r ProfileReading) Profile() Profile {
	if r.Newest != nil {
		return r.Newest.Target
	}
	return r.Baseline
}

// check refuses a reading that does not hold together, which the service cannot take as a
// verified history: one with no head, a profile that is neither legacy nor native, or a newest
// move from legacy to native that is no transition to native, or is newer than the newest
// transition or held where no transition is.
func (r ProfileReading) check() error {
	known := func(p Profile) bool { return p.Name == ProfileLegacy || p.Name == ProfileNative }
	switch {
	case r.Head == "":
		return errors.New("the reading names no verified head")
	case !known(r.Baseline):
		return fmt.Errorf("the baseline profile %q is no admission profile", r.Baseline.Name)
	case r.Newest != nil && !known(r.Newest.Target):
		return fmt.Errorf("the newest transition's target %q is no admission profile", r.Newest.Target.Name)
	case r.NewestMove == nil:
		return nil
	case r.Newest == nil:
		return errors.New("the reading holds a move from legacy to native but no newest transition")
	case r.NewestMove.Target.Name != ProfileNative:
		return fmt.Errorf("the newest move from legacy to native targets %q", r.NewestMove.Target.Name)
	case r.NewestMove.Place > r.Newest.Place:
		return fmt.Errorf("the newest move from legacy to native, at %d, is newer than the newest transition, at %d", r.NewestMove.Place, r.Newest.Place)
	}
	return nil
}

// ErrProfileHistoryUnverified is wrapped by the error of a ProfileHistory read that could not
// verify the complete chain through its head under the transition contract.
var ErrProfileHistoryUnverified = errors.New("catchup: the transition history could not be verified as the complete chain")

// ProfileHistory reads a session's verified transition history: the reader verifies the complete
// chain through its locked head and answers the session's reading under that head. It answers an
// error, ErrProfileHistoryUnverified among them, for a read that failed or a chain it could not
// verify; the service never takes such a read as a history with no transition.
type ProfileHistory interface {
	ReadProfile(ctx context.Context, sid string) (ProfileReading, error)
}

// transferPendingRefusal is the transfer_pending refusal with its retry, the interval
// listenerwire.CatchupUnavailableRetryAfterMs after which the library registers again.
func transferPendingRefusal() error {
	retry := uint64(listenerwire.CatchupUnavailableRetryAfterMs)
	return &refusedError{&listenerwire.CatchupRefusal{Code: listenerwire.CatchupRefusalTransferPending, RetryAfterMs: &retry}}
}

// profileGate is what a session's verified history says of its registration: whether the session
// moved from legacy to native, the transfer id the reason of its newest such move names, empty when
// that reason names none, and that move's place in the transition chain.
type profileGate struct {
	moved      bool
	transferID string
	place      uint64
}

func (s *Service) verifiedReading(ctx context.Context, sid string) (ProfileReading, error) {
	reading, err := s.history.ReadProfile(ctx, sid)
	if err == nil {
		err = reading.check()
	}
	return reading, err
}

func (r ProfileReading) moveGate() profileGate {
	if r.NewestMove == nil {
		return profileGate{}
	}
	transferID, _ := native.ParseTransitionReason(r.NewestMove.Reason)
	return profileGate{moved: true, transferID: transferID, place: r.NewestMove.Place}
}

// readProfile reads the verified transition history of session sid (verifiedReading), for a
// registration and for a charge of the sender budget alike. A read that fails, or a reading
// that does not hold together, is refused unavailable with its retry: it is never taken as a history
// with no move.
func (s *Service) readProfile(ctx context.Context, sid string) (ProfileReading, error) {
	reading, err := s.verifiedReading(ctx, sid)
	if err != nil {
		s.logger.Warn("catch-up answered unavailable: the session's verified transition history could not be read", "session", sid, "error", err)
		return ProfileReading{}, &refusedError{unavailableRefusal()}
	}
	return reading, nil
}

// admission is what r says of a registration of its session or of a charge of its sender budget. A
// session whose verified current profile is legacy is refused transfer_pending, as the parent design
// refuses a context of an unmoved session. A session whose history holds no move from legacy to
// native, such as one created native, has no transfer; one whose history holds one is moved, under
// the newest such move.
func (r ProfileReading) admission() (profileGate, error) {
	if r.Profile().Name == ProfileLegacy {
		return profileGate{}, transferPendingRefusal()
	}
	return r.moveGate(), nil
}

func (s *Service) registrationGate(ctx context.Context, sid string) (profileGate, error) {
	reading, err := s.readProfile(ctx, sid)
	if err != nil {
		return profileGate{}, err
	}
	s.sightMove(sid, reading.moveGate())
	return reading.admission()
}

// TransferLatchWrittenBackSeries counts the activation latches that a committing registration of a
// moved session wrote back from its activated transfer key, where the slot record it read before
// its batch held no latch or one below the move's place in the chain, also where the commit's answer
// is lost: each a latch left missing or low by a restore of envoy_context_records that
// envoy_transfers did not share, by a restore of envoy_transfers to before an operator's or a fault's
// delete of the session's transfer key after the collector deleted the session's slot record, or by
// an operator's write or a fault. It alerts at its first count.
const TransferLatchWrittenBackSeries = "envoy_catchup_transfer_latch_written_back_total"

// activation is what a registration that activates a transfer takes from it: the head's
// activation member, the transfer id, start and floor_unknown of the open transfer key, which the
// registration's record and answer carry; the subjects of the transfer's topic keys, which the
// registration follows whatever its request asks; and the session's activation latch its slot
// record's batch writes.
type activation struct {
	transfer listenerwire.CatchupHeadTransfer
	followed []string
	latch    listenerwire.CatchupSlotLatch
}

// latchHolds reports whether latch, a session's activation latch, holds back the binding of a
// transfer whose move stands at place: a transfer at or below the latch's place is ordinary for the
// session. A session's transition places only rise, so a stale read, which can only show an older
// transfer or an older state of the latched one, binds nothing again.
func latchHolds(latch *listenerwire.CatchupSlotLatch, place uint64) bool {
	return latch != nil && place <= latch.Place
}

// admitTransfer is the transfer gate of a registration of session sid, a moved session whose newest
// move gate names, with each read on conn, the registration attempt's connection, and slots the
// session's slot record as the attempt read it: it reads the session's transfer key (transferKey)
// and answers the activation the registration makes, nil for an ordinary registration, or the
// refusal (judgeKey). A key that is missing, or that holds another transfer id, is refused
// transfer_pending and records a missing-key sighting (sightKey), which counts nothing until a
// confirming read confirms it. Under prepared, committed and aborted the registration is refused
// transfer_pending. Under activated it is ordinary, whatever records of the session have expired,
// where the slot record's latch holds the newest move's place in the chain (latchHolds), whatever
// the key's own transition place, and a key at another place than the move's records a sighting;
// otherwise a key at that place has the registration write the latch back, and a key at another
// place is refused transfer_pending and records a sighting. Under open whose source_stream is not
// the digest of ENVOY_NOTIFICATIONS' identity now (native.TransferDigest) it is refused
// transfer_pending; under open with that digest it is ordinary where the slot record's latch holds
// the move's place back (latchHolds), a key whose place is not that place is refused
// transfer_pending and records a sighting, and otherwise it is the activation, whose latch names the
// transfer at that place: the start and floor_unknown are the key's, and the followed subjects those
// of the transfer's topic keys (transferTopics), refused too_many_topics past
// listenerwire.CatchupTopicsMax. An activation reads the transfer key, the listing of its topic keys
// and each topic key in answers that name one last sequence of envoy_transfers, read before and
// after them, and reads them all again where a write landed among them.
func (s *Service) admitTransfer(ctx context.Context, conn *bus.Client, sid string, gate profileGate, slots listenerwire.CatchupSlotRecord) (*activation, error) {
	activated, _, err := s.transferGate(ctx, conn, sid, gate, slots)
	return activated, err
}

type keyVerdict int

const (
	keyMissing keyVerdict = iota
	keyAtOtherPlace
	keyHeldBackAtOtherPlace
	keyPending
	keyHeldBack
	keyWritesBack
	keyActivates
)

func (v keyVerdict) mismatch() bool {
	return v == keyMissing || v == keyAtOtherPlace || v == keyHeldBackAtOtherPlace
}

func judgeKey(sid string, gate profileGate, key native.Transfer, held bool, latch *listenerwire.CatchupSlotLatch) keyVerdict {
	if !held || gate.transferID == "" || key.TransferID != gate.transferID || key.SessionID != sid {
		return keyMissing
	}
	keyPlace := keySeenOf(key, held, false).place
	switch key.State {
	case native.TransferActivated:
		switch {
		case latchHolds(latch, gate.place) && keyPlace != gate.place:
			return keyHeldBackAtOtherPlace
		case latchHolds(latch, gate.place):
			return keyHeldBack
		case keyPlace != gate.place:
			return keyAtOtherPlace
		}
		return keyWritesBack
	case native.TransferOpen:
		switch {
		case latchHolds(latch, gate.place):
			return keyHeldBack
		case key.Commit == nil || keyPlace != gate.place:
			return keyAtOtherPlace
		}
		return keyActivates
	}
	return keyPending
}

func judgeOpenSource(key native.Transfer, identity string, verdict keyVerdict) (keyVerdict, error) {
	source, err := native.TransferDigest(identity)
	if err != nil {
		return 0, fmt.Errorf("the digest of %s's identity: %w", bus.Stream, err)
	}
	if key.SourceStream != source {
		return keyPending, nil
	}
	return verdict, nil
}

func (s *Service) transferGate(ctx context.Context, conn *bus.Client, sid string, gate profileGate, slots listenerwire.CatchupSlotRecord) (*activation, *listenerwire.CatchupSlotLatch, error) {
	for {
		before, err := conn.StreamStatus(ctx, transfersStream, "")
		if err != nil {
			return nil, nil, fmt.Errorf("read the state of %s: %w", transfersStream, err)
		}
		key, held, err := s.transferKey(ctx, conn, sid)
		if err != nil {
			return nil, nil, err
		}
		verdict := judgeKey(sid, gate, key, held, slots.Latch)
		if key.State == native.TransferOpen && verdict != keyMissing {
			identity, err := s.notificationsIdentity(ctx, conn)
			if err != nil {
				return nil, nil, err
			}
			if verdict, err = judgeOpenSource(key, identity, verdict); err != nil {
				return nil, nil, err
			}
		}
		seen := keySeenOf(key, held, latchHolds(slots.Latch, gate.place))
		s.sightKey(sid, gate, seen, verdict.mismatch())
		switch verdict {
		case keyMissing, keyAtOtherPlace, keyPending:
			return nil, nil, transferPendingRefusal()
		case keyHeldBack, keyHeldBackAtOtherPlace:
			return nil, nil, nil
		case keyWritesBack:
			return nil, &listenerwire.CatchupSlotLatch{Transfer: key.TransferID, Place: seen.place}, nil
		}
		followed, listing, err := s.transferTopics(ctx, conn, sid, key.TransferID)
		if err != nil {
			return nil, nil, err
		}
		after, err := conn.StreamStatus(ctx, transfersStream, "")
		if err != nil {
			return nil, nil, fmt.Errorf("read the state of %s again: %w", transfersStream, err)
		}
		if listing.ID != before.ID || listing.LastSequence != before.LastSequence || after.ID != before.ID || after.LastSequence != before.LastSequence {
			s.logger.Info("catch-up reads a session's transfer again: envoy_transfers took a write among its reads",
				"session", sid, "transfer_id", key.TransferID, "before", before.LastSequence, "listing", listing.LastSequence, "after", after.LastSequence)
			continue
		}
		if len(followed) > listenerwire.CatchupTopicsMax {
			return nil, nil, contextRule(native.ContextRefusalTooManyTopics)
		}
		return &activation{
			transfer: listenerwire.CatchupHeadTransfer{ID: key.TransferID, Start: key.Commit.Start, FloorUnknown: key.Commit.FloorUnknown()},
			followed: followed,
			latch:    listenerwire.CatchupSlotLatch{Transfer: key.TransferID, Place: seen.place},
		}, nil, nil
	}
}

// transferKey is session sid's transfer key (native.TransferKeySubject) as the leader of the
// envoy_transfers bucket's stream holds it, and false when the key holds none: no write, a delete
// or a purge. A value that does not decode as a transfer is an error, and the registration is
// answered unavailable.
func (s *Service) transferKey(ctx context.Context, conn *bus.Client, sid string) (native.Transfer, bool, error) {
	subject, err := native.TransferKeySubject(sid)
	if err != nil {
		return native.Transfer{}, false, err
	}
	if hook := s.hooks.transferKeyReadFails; hook != nil {
		if err := hook(ctx, sid); err != nil {
			return native.Transfer{}, false, fmt.Errorf("read the transfer key of session %s: %w", sid, err)
		}
	}
	msg, held, err := s.keyValue(ctx, conn, transfersStream, subject)
	if err != nil || !held {
		return native.Transfer{}, false, err
	}
	key, err := native.DecodeTransfer(msg.Data)
	if err != nil {
		return native.Transfer{}, false, fmt.Errorf("read the transfer key of session %s: %w", sid, err)
	}
	return key, true, nil
}

// transferTopics is the subjects of the topic keys of transfer transferID of session sid,
// t.<tkey>.<topic> of envoy_transfers (native.TransferTopicKeySubject), in bytewise order, and the
// listing they were read from: each key's newest value as the leader of the bucket's stream holds
// it, read against the topic digest its key names (native.DecodeTransferTopic). The keys are the
// subjects of the bucket's stream under the transfer's own prefix (bus.Client.StreamStatus), so
// every topic key the transfer holds counts toward the topic limit; one whose newest write is a
// delete or a purge holds no subject. A transfer's topic keys are written before it opens, so a
// listed key whose read answers "no message", once read again while the leader's index still lists
// it (readKey) or with the index no longer listing it, shows no topic gone, and is an error. So are
// a key under that prefix that is no topic key of the transfer and a value its key's digest does
// not name, and the registration is answered unavailable.
func (s *Service) transferTopics(ctx context.Context, conn *bus.Client, sid, transferID string) ([]string, bus.StreamStatus, error) {
	// Every topic key of the transfer is the subject of any one of them less its last token, its
	// topic digest, followed by another digest.
	some := strings.Repeat("0", 2*sha256.Size)
	subject, err := native.TransferTopicKeySubject(sid, transferID, some)
	if err != nil {
		return nil, bus.StreamStatus{}, err
	}
	prefix := strings.TrimSuffix(subject, some)
	status, err := conn.StreamStatus(ctx, transfersStream, prefix+"*")
	if err != nil {
		return nil, bus.StreamStatus{}, fmt.Errorf("read the topic keys of transfer %s of session %s: %w", transferID, sid, err)
	}
	var followed []string
	for key := range status.Subjects {
		topic := strings.TrimPrefix(key, prefix)
		if want, err := native.TransferTopicKeySubject(sid, transferID, topic); err != nil || want != key {
			return nil, bus.StreamStatus{}, fmt.Errorf("transfer %s of session %s holds %s, which is no topic key of it", transferID, sid, key)
		}
		msg, read, err := s.readKey(ctx, conn, transfersStream, key, ReadMissKey)
		if err != nil {
			return nil, bus.StreamStatus{}, fmt.Errorf("read the topic key %s: %w", key, err)
		}
		if read == keyUnlisted {
			return nil, bus.StreamStatus{}, fmt.Errorf("the topic key %s, which the listing of transfer %s named, read as no message", key, transferID)
		}
		if read == keyMarker {
			continue
		}
		subject, err := native.DecodeTransferTopic(msg.Data, topic)
		if err != nil {
			return nil, bus.StreamStatus{}, fmt.Errorf("read the topic key %s: %w", key, err)
		}
		followed = append(followed, subject)
	}
	slices.Sort(followed)
	return followed, status, nil
}

// notificationsIdentity is ENVOY_NOTIFICATIONS' identity now, from its stream metadata, which its
// leader answers on conn (bus.Client.StreamStatus): the source stream whose digest a transfer's
// source_stream names, and whose digest a registration's registration_stream is.
func (s *Service) notificationsIdentity(ctx context.Context, conn *bus.Client) (string, error) {
	status, err := conn.StreamStatus(ctx, bus.Stream, "")
	if err != nil {
		return "", fmt.Errorf("read the stream information of %s: %w", bus.Stream, err)
	}
	if status.ID == "" {
		return "", fmt.Errorf("%s names no stream identity under its metadata key %s", bus.Stream, bus.StreamIDMetadataKey)
	}
	return status.ID, nil
}
