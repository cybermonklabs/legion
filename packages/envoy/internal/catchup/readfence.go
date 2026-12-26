package catchup

import (
	"context"
	"errors"
	"fmt"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// R7's read fence: a reader whose decision under a head does more than hold back proves that head
// current with one write, an empty value under the session's read-fence key r.<sid>
// (native.ContextReadFenceKey) that expects the head key's subject at the revision the reader read.
// The stream's leader checks the expectation before it proposes, so an acknowledgement proves that
// no later head had committed when the fence did, which a deposed leader that answered the read
// cannot give. The key expects nothing of itself, so fences of different contexts of one session
// never refuse each other. The bucket's source takes only head subjects and the sync subject, so
// the key never reaches ENVOY_NOTIFICATIONS, and the collector deletes it with the session's last
// head (collect.go).

// readFenceCause is why a reader fences its head, the cause label of ReadFencesSeries.
type readFenceCause string

const (
	readFenceStoredRead      readFenceCause = "stored_read"
	readFenceUnknown         readFenceCause = "unknown"
	readFenceDispatchRemoval readFenceCause = "dispatch_removal"
)

// ReadFencesSeries counts each read fence by its cause and its outcome.
const ReadFencesSeries = "envoy_catchup_read_fences_total"

// The outcomes of a read fence, the outcome label of ReadFencesSeries.
const (
	readFenceAcknowledged = "acknowledged"
	readFenceRefused      = "refused"
	readFenceUnanswered   = "unanswered"
)

// readFenceCauses and readFenceOutcomes are every label value of ReadFencesSeries, each series
// declared at 0 at the start.
var (
	readFenceCauses   = []readFenceCause{readFenceStoredRead, readFenceUnknown, readFenceDispatchRemoval}
	readFenceOutcomes = []string{readFenceAcknowledged, readFenceRefused, readFenceUnanswered}
)

// unknownCauseKey holds, in a ctx, the cause of each read fence that an unknown answer under that
// ctx waits for.
type unknownCauseKey struct{}

// withUnknownCause is ctx, under which each read fence that an unknown answer waits for counts
// under cause. The cause travels with the request, not the call site, because Dispatch's removal
// commits through the session's own unfollow (changeTopics), whose fences count as its own.
func withUnknownCause(ctx context.Context, cause readFenceCause) context.Context {
	return context.WithValue(ctx, unknownCauseKey{}, cause)
}

// unknownCause is the cause of a read fence that an unknown answer under ctx waits for:
// readFenceUnknown, unless withUnknownCause set another.
func unknownCause(ctx context.Context) readFenceCause {
	if cause, ok := ctx.Value(unknownCauseKey{}).(readFenceCause); ok {
		return cause
	}
	return readFenceUnknown
}

// readFence proves h, the head of context h.cid of session h.sid that conn read at the leader,
// current. Over a head key that held a message, a value, a creation record or a delete marker, it
// stores an empty value under r.<sid> while the head key's subject is still at h.revision
// (bus.Client.PutKeyIfSubjectAt). Over a head key that answered "no message" it makes the
// expect-empty write through the guard on the head key's subject (createIfAbsent), which sends
// nothing where the guard finds any message there. It answers nil on an acknowledgement; an error
// wrapping errHeadMoved where the head moved, another write of its subject was in flight or the
// guard found a message, after which the reader reads the head again and decides again; and the
// unavailable refusal where no acknowledgement came within recordAttemptWait or the write failed
// otherwise. Each fence counts once under its cause and outcome.
func (s *Service) readFence(ctx context.Context, conn *bus.Client, h head, cause readFenceCause) error {
	ctx, cancelWrite := headWriteContext(ctx)
	defer cancelWrite()
	attempted, err := s.storeReadFence(ctx, conn, h)
	if !attempted {
		return err
	}
	switch {
	case err == nil:
		s.readFences.Inc([2]string{"cause", string(cause)}, [2]string{"outcome", readFenceAcknowledged})
		return nil
	case errors.Is(err, errHeadMoved), errors.Is(err, bus.ErrWrongLastSequence), errors.Is(err, bus.ErrSubjectInFlight),
		errors.Is(err, bus.ErrSubjectExists), errors.Is(err, bus.ErrCreateUnknown):
		s.readFences.Inc([2]string{"cause", string(cause)}, [2]string{"outcome", readFenceRefused})
		return fmt.Errorf("the read fence of %s.%s at %d: %w: %w", h.sid, h.cid, h.revision, errHeadMoved, err)
	}
	s.readFences.Inc([2]string{"cause", string(cause)}, [2]string{"outcome", readFenceUnanswered})
	s.logger.Warn("catch-up answered unavailable: its read fence was not acknowledged", "session", h.sid, "context", h.cid, "revision", h.revision, "cause", cause, "error", err)
	return refusedWith(listenerwire.CatchupRefusalUnavailable)
}

func (s *Service) storeReadFence(ctx context.Context, conn *bus.Client, h head) (attempted bool, err error) {
	key, err := native.ContextReadFenceKey(h.sid)
	if err != nil {
		return false, err
	}
	subject, err := native.ContextHeadKeySubject(h.sid, h.cid)
	if err != nil {
		return false, err
	}
	if h.revision == 0 {
		_, err = s.createIfAbsent(ctx, conn, contextRecordsStream, subject, kindReadFence, func(ctx context.Context, expected uint64) (uint64, error) {
			if expected != 0 {
				return 0, errHeadMoved
			}
			s.hooks.bucketWrites(ctx, keyPrefix()+key)
			if err := s.beforeBucketSend(ctx, keyPrefix()+key, false); err != nil {
				return 0, err
			}
			attempt, cancel := context.WithTimeout(ctx, s.hooks.recordAttemptWait())
			defer cancel()
			if err := s.hooks.conditional(attempt, kindReadFence, keyPrefix()+key, expected); err != nil {
				return 0, err
			}
			return conn.PutKeyIfSubjectEmpty(attempt, native.ContextRecordsBucket, key, nil, subject)
		})
		return true, err
	}
	s.hooks.bucketWrites(ctx, keyPrefix()+key)
	if err := s.beforeBucketSend(ctx, keyPrefix()+key, false); err != nil {
		return false, err
	}
	attempt, cancel := context.WithTimeout(ctx, s.hooks.recordAttemptWait())
	defer cancel()
	if err = s.hooks.conditional(attempt, kindReadFenceAbove, keyPrefix()+key, h.revision); err == nil {
		_, err = conn.PutKeyIfSubjectAt(attempt, native.ContextRecordsBucket, key, nil, subject, h.revision)
	}
	return true, err
}
