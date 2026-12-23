package oauthstore

import (
	"context"
	"testing"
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
