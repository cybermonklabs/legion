package catchup

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// The transfer gate of a registration: before it admits a native session's registration, the
// service reads the session's verified transition history (ProfileHistory) and, for a moved
// session, its transfer key in envoy_transfers (native.DecodeTransfer), and answers by the parent
// design's "Cohorts and rollback".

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
// moved from legacy to native, and the transfer id the reason of its newest such move names, empty
// when that reason names none.
type profileGate struct {
	moved      bool
	transferID string
}

// readProfile reads the verified transition history of session sid (Config.ProfileHistory). A
// read that fails, or a reading that does not hold together, is refused unavailable with its retry:
// it is never taken as a history with no move. A session whose verified current profile is legacy
// is refused transfer_pending, as the parent design refuses a context of an unmoved session. A
// session whose history holds no move from legacy to native, such as one created native, has no
// transfer; one whose history holds one is moved, under the newest such move.
func (s *Service) readProfile(ctx context.Context, sid string) (profileGate, error) {
	reading, err := s.history.ReadProfile(ctx, sid)
	if err == nil {
		err = reading.check()
	}
	if err != nil {
		s.logger.Warn("catch-up answered a registration unavailable: the session's verified transition history could not be read", "session", sid, "error", err)
		return profileGate{}, &refusedError{unavailableRefusal()}
	}
	if reading.Profile().Name == ProfileLegacy {
		return profileGate{}, transferPendingRefusal()
	}
	if reading.NewestMove == nil {
		return profileGate{}, nil
	}
	transferID, _ := native.ParseTransitionReason(reading.NewestMove.Reason)
	return profileGate{moved: true, transferID: transferID}, nil
}

// admitTransfer is the transfer gate of a registration of session sid, a moved session whose
// newest move names transferID: it reads the session's transfer key (transferKey) and answers the
// transfer the registration activates, nil for an ordinary registration, or the refusal. A key that
// is missing, or that holds another transfer id, is refused transfer_pending and raises the alert:
// the counter envoy_catchup_transfer_key_missing_total and an error log naming the session. Under
// prepared, committed and aborted the registration is refused transfer_pending; under activated it
// is ordinary, whatever records of the session have expired; under open with another
// source_stream_id than ENVOY_NOTIFICATIONS' identity now it is refused transfer_pending, and with
// that identity it is ordinary when a registration record of the session has already activated the
// transfer (activationRecorded), and otherwise the activation, which takes the start and the
// followed subjects from the key (native.Transfer.Registration).
func (s *Service) admitTransfer(ctx context.Context, sid, transferID string) (*native.TransferRegistration, error) {
	key, held, err := s.transferKey(ctx, sid)
	if err != nil {
		return nil, err
	}
	if !held || transferID == "" || key.TransferID != transferID || key.SessionID != sid {
		s.transferKeyMissing.Inc()
		s.logger.Error("catch-up holds a moved session's registration: its transfer key is missing or names another transfer than its newest move from legacy to native",
			"session", sid, "transfer_id", transferID, "key_held", held, "key_transfer_id", key.TransferID)
		return nil, transferPendingRefusal()
	}
	switch key.State {
	case native.TransferActivated:
		return nil, nil
	case native.TransferOpen:
		identity, err := s.notificationsIdentity(ctx)
		if err != nil {
			return nil, err
		}
		if key.SourceStreamID != identity {
			return nil, transferPendingRefusal()
		}
		recorded, err := s.activationRecorded(ctx, sid, key.TransferID)
		if err != nil || recorded {
			return nil, err
		}
		registration, err := key.Registration()
		if err != nil {
			return nil, err
		}
		return &registration, nil
	default:
		return nil, transferPendingRefusal()
	}
}

// transferKey is session sid's transfer key (native.TransferKeySubject) as the leader of the
// envoy_transfers bucket's stream holds it, and false when the key holds none: no write, a delete
// or a purge. A value that does not decode as a transfer is an error, and the registration is
// answered unavailable.
func (s *Service) transferKey(ctx context.Context, sid string) (native.Transfer, bool, error) {
	subject, err := native.TransferKeySubject(sid)
	if err != nil {
		return native.Transfer{}, false, err
	}
	msg, held, err := s.keyValue(ctx, transfersStream, subject)
	if err != nil || !held {
		return native.Transfer{}, false, err
	}
	key, err := native.DecodeTransfer(msg.Data)
	if err != nil {
		return native.Transfer{}, false, fmt.Errorf("read the transfer key of session %s: %w", sid, err)
	}
	return key, true, nil
}

// notificationsIdentity is ENVOY_NOTIFICATIONS' identity now, from its stream metadata, which its
// leader answers: the source stream a transfer's source_stream_id names.
func (s *Service) notificationsIdentity(ctx context.Context) (string, error) {
	info, err := s.notifications.Info(ctx)
	if err != nil {
		return "", fmt.Errorf("read the stream information of %s: %w", bus.Stream, err)
	}
	identity := info.Config.Metadata[bus.StreamIDMetadataKey]
	if identity == "" {
		return "", fmt.Errorf("%s names no stream identity under its metadata key %s", bus.Stream, bus.StreamIDMetadataKey)
	}
	return identity, nil
}

// activationRecorded reports whether a registration record of session sid holds the activation of
// transfer transferID: each context record of the session, read forward at the leader of
// ENVOY_NOTIFICATIONS, that is a registration whose transfer member names it.
func (s *Service) activationRecorded(ctx context.Context, sid, transferID string) (bool, error) {
	filter := contextFilter(sid)
	for next := uint64(1); ; {
		msg, err := bus.NextBySubject(ctx, s.js, bus.Stream, filter, next)
		if errors.Is(err, jetstream.ErrMsgNotFound) {
			return false, nil
		}
		if err != nil {
			return false, fmt.Errorf("read the context records of session %s from %d: %w", sid, next, err)
		}
		record, err := listenerwire.DecodeCatchup[listenerwire.CatchupContextRecord](msg.Data)
		if err == nil && record.Kind == listenerwire.CatchupContextRegistration && record.Transfer != nil && record.Transfer.TransferID == transferID {
			return true, nil
		}
		next = msg.Sequence + 1
	}
}
