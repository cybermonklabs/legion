package catchup

import (
	"context"
	"errors"
	"time"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// The key readers of inventory L1, each called on s's pinned connection as its request or pass
// calls it, for a test that answers their reads through the store seams.

// ReadMissPersistingForTest reports whether err is a miss that remained after a reader's second
// read (errReadMissPersisting).
func ReadMissPersistingForTest(err error) bool { return errors.Is(err, errReadMissPersisting) }

// PositionForTest is context cid of session sid's position (position), and whether it holds one.
func PositionForTest(ctx context.Context, s *Service, sid, cid string) (native.NativePosition, bool, error) {
	conn, err := s.pinned()
	if err != nil {
		return native.NativePosition{}, false, err
	}
	return s.position(ctx, conn, sid, cid)
}

// AdmitTransferForTest is the transfer gate of a registration of session sid moved by transferID,
// whose move stands at place in the session's transition chain (admitTransfer), on the session's
// slot record as the leader holds it: the subjects an activation follows, nil for an ordinary
// registration.
func AdmitTransferForTest(ctx context.Context, s *Service, sid, transferID string, place uint64) ([]string, error) {
	conn, err := s.pinned()
	if err != nil {
		return nil, err
	}
	slots, _, err := s.readSlots(ctx, conn, sid)
	if err != nil {
		return nil, err
	}
	activation, err := s.admitTransfer(ctx, conn, sid, profileGate{moved: true, transferID: transferID, place: place}, slots)
	if err != nil || activation == nil {
		return nil, err
	}
	return activation.followed, nil
}

// GenerationSeenForTest is the stored time of the generation key of envoy_context_records'
// identity now (generationSeen), zero while the key does not exist.
func GenerationSeenForTest(ctx context.Context, s *Service) (time.Time, error) {
	conn, err := s.pinned()
	if err != nil {
		return time.Time{}, err
	}
	bucket, err := conn.StreamStatus(ctx, contextRecordsStream, "")
	if err != nil {
		return time.Time{}, err
	}
	return s.generationSeen(ctx, conn, bucket.ID)
}

// RegistrationForTest is the topics and the scope that the registration in force of context cid
// of session sid takes from its texts and authority parts (registrationOf).
func RegistrationForTest(ctx context.Context, s *Service, sid, cid string) ([]string, string, error) {
	conn, err := s.pinned()
	if err != nil {
		return nil, "", err
	}
	h, err := s.readHead(ctx, conn, sid, cid)
	if err != nil {
		return nil, "", err
	}
	if h.value == nil {
		return nil, "", errors.New("the head holds no registration")
	}
	reg, err := s.registrationOf(ctx, conn, h, native.ContextRetirementPair{})
	return reg.topics, reg.scope.scope, err
}

// ManifestRequestForTest is the scope and the topics a registration's manifest takes from its
// staged parts and texts (manifestRequest).
func ManifestRequestForTest(ctx context.Context, s *Service, sid, cid string, manifest native.ContextManifest) (string, []string, error) {
	conn, err := s.pinned()
	if err != nil {
		return "", nil, err
	}
	request, err := s.manifestRequest(ctx, conn, sid, cid, listenerwire.CatchupRegisterRequest{}, manifest)
	return request.Scope, request.Topics, err
}

// ReadProgressForTest is predecessor pred's progress key of context cid of session sid
// (readProgress): its last revision, and whether it holds no value.
func ReadProgressForTest(ctx context.Context, s *Service, sid, cid, pred, identity string) (uint64, bool, error) {
	conn, err := s.pinned()
	if err != nil {
		return 0, false, err
	}
	key, err := s.readProgress(ctx, conn, sid, cid, pred, identity)
	return key.last, key.empty, err
}

// ReadHeadForTest is the revision of context cid of session sid's head key (readHead), 0 for none.
func ReadHeadForTest(ctx context.Context, s *Service, sid, cid string) (uint64, error) {
	conn, err := s.pinned()
	if err != nil {
		return 0, err
	}
	h, err := s.readHead(ctx, conn, sid, cid)
	return h.revision, err
}

// EnsureKeyForTest stores value under key of context cid of session sid where the key holds none
// or an old value, fenced on the head its read finds (ensureKey).
func EnsureKeyForTest(ctx context.Context, s *Service, sid, cid, key string, value []byte) error {
	ctx, request, _ := s.beginContextBudgetRequest(ctx, sid, cid)
	defer func() { request.finish(time.Now()) }()
	conn, err := s.pinned()
	if err != nil {
		return err
	}
	return s.ensureKey(ctx, conn, sid, cid, key, value, 0)
}

// SyncKeyForTest is h.sync's last revision (syncKey), 0 while it holds no sync.
func SyncKeyForTest(ctx context.Context, s *Service) (uint64, error) {
	conn, err := s.pinned()
	if err != nil {
		return 0, err
	}
	revision, _, err := s.syncKey(ctx, conn)
	return revision, err
}

// SyncLandedForTest is the sequence in ENVOY_NOTIFICATIONS of the sync record that names revision
// or a later one under the head epoch now (syncLanded), 0 for none.
func SyncLandedForTest(ctx context.Context, s *Service, revision uint64) (uint64, error) {
	conn, err := s.pinned()
	if err != nil {
		return 0, err
	}
	epoch, err := s.currentHeadEpoch(ctx, conn)
	if err != nil {
		return 0, err
	}
	anchor, err := s.syncLanded(ctx, conn, epoch, revision)
	return anchor.seq, err
}
