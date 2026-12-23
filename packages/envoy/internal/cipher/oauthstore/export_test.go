package oauthstore

import (
	"context"
	"testing"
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
