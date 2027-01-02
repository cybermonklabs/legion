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

const (
	HideLostProjects   = hideLostProjects
	LossPlans          = lossPlans
	SweepPlans         = sweepPlans
	SweepRefreshDelete = sweepRefreshDelete
	UnwrittenEndsQuery = unwrittenEnds
)

func EndGrantStatements() []string { return endGrants }

func EndTokenStatements() []string { return endTokens }

func SweepStatements() map[string]string {
	statements := map[string]string{}
	for _, q := range sweepStatements {
		statements[q.what] = q.sql
	}
	return statements
}

func SetPodSessionWriteHook(s *Store, hook func(ctx context.Context)) {
	s.testWriteHook = hook
}

func SetIssuerClock(s *Store, now func() time.Time) {
	s.issuers.now = now
}

func SetIssuerReadHook(s *Store, hook func(ctx context.Context) error) {
	s.issuers.read = hook
}

func PinnedIssuer(ctx context.Context) (generation int64, signer string, readAt time.Time, ok bool) {
	snapshot, err := pinned(ctx)
	if err != nil {
		return 0, "", time.Time{}, false
	}
	return snapshot.generation, snapshot.signer.id, snapshot.readAt, true
}

func IssuerReadInFlight(s *Store) bool {
	s.issuers.mu.Lock()
	defer s.issuers.mu.Unlock()
	return s.issuers.reading != nil
}
