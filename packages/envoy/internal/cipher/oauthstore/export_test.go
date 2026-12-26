package oauthstore

import (
	"context"
	"testing"
	"time"
)

func SetSweepBatch(t *testing.T, n int) {
	old := sweepBatch
	sweepBatch = n
	t.Cleanup(func() { sweepBatch = old })
}

func SetSweepMaxBatches(t *testing.T, n int) {
	old := sweepMaxBatches
	sweepMaxBatches = n
	t.Cleanup(func() { sweepMaxBatches = old })
}

func SetPodSessionWriteHook(s *Store, hook func(ctx context.Context)) {
	s.testWriteHook = hook
}

// SetIssuerClock makes s count the age of its issuer ring snapshots on now, which must be safe to
// call from s's background reads. Set it before s first pins the ring.
func SetIssuerClock(s *Store, now func() time.Time) {
	s.issuers.now = now
}

// SetIssuerReadHook makes each primary read of s's issuer ring run hook first, with the read's
// own context; an error hook answers fails the read. A hook that blocks holds the read in flight,
// as a slow or paused primary does. Set it before s first pins the ring.
func SetIssuerReadHook(s *Store, hook func(ctx context.Context) error) {
	s.issuers.read = hook
}

// PinnedIssuer answers the generation, the signer's key id and the read start of the ring
// snapshot ctx carries, and false where it carries none.
func PinnedIssuer(ctx context.Context) (generation int64, signer string, readAt time.Time, ok bool) {
	snapshot, err := pinned(ctx)
	if err != nil {
		return 0, "", time.Time{}, false
	}
	return snapshot.generation, snapshot.signer.id, snapshot.readAt, true
}

// IssuerReadInFlight reports whether a read of s's issuer ring is in flight.
func IssuerReadInFlight(s *Store) bool {
	s.issuers.mu.Lock()
	defer s.issuers.mu.Unlock()
	return s.issuers.reading != nil
}
