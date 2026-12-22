package oauthstore

import (
	"context"
	"testing"
	"time"
)

// SetSweepBatch sets sweepBatch to n for the rest of t.
func SetSweepBatch(t *testing.T, n int) {
	old := sweepBatch
	sweepBatch = n
	t.Cleanup(func() { sweepBatch = old })
}

// SetSweepMaxBatches sets sweepMaxBatches to n for the rest of t.
func SetSweepMaxBatches(t *testing.T, n int) {
	old := sweepMaxBatches
	sweepMaxBatches = n
	t.Cleanup(func() { sweepMaxBatches = old })
}

// SetPodSessionWriteHook sets s's testWriteHook to hook: writePodSession runs it once its insert of
// a pod's first registration for a session has returned, before RegisterPodSession commits, given
// the context that carries that write's transaction.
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

// SweepStatement is one of Sweep's statements: what it sweeps, its SQL and arguments for a batch
// of 1000, and whether it picks the batch (so its plan must cut with a Limit).
type SweepStatement struct {
	What, SQL  string
	Args       []any
	PicksBatch bool
}

// SweepStatements answers Sweep's statements, in the order it runs them.
func SweepStatements() []SweepStatement {
	out := make([]SweepStatement, 0, len(sweepStatements)+2)
	for _, q := range sweepStatements {
		out = append(out, SweepStatement{What: q.what, SQL: q.sql, Args: []any{1000}, PicksBatch: true})
	}
	return append(out,
		SweepStatement{What: "refresh token candidates", SQL: sweepRefreshCandidates, Args: []any{1000, time.Time{}, ""}, PicksBatch: true},
		SweepStatement{What: "refresh token families", SQL: sweepRefreshDelete, Args: []any{[]string{"a", "b"}}})
}

// SweepRefreshCandidates and SweepRefreshDelete are the refresh sweep's two statements: its batch of
// candidates after a cursor, and its delete of the spent ones among them.
const (
	SweepRefreshCandidates = sweepRefreshCandidates
	SweepRefreshDelete     = sweepRefreshDelete
)

// RefreshFamilyEndOtherBranches, RefreshFamilyCredentials and RefreshFamilyRevoke are the statements
// that read a refresh token family by its request_id outside the sweep.
const (
	RefreshFamilyEndOtherBranches = refreshFamilyEndOtherBranches
	RefreshFamilyCredentials      = refreshFamilyCredentials
	RefreshFamilyRevoke           = refreshFamilyRevoke
)
