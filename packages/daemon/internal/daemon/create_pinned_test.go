package daemon

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

func createPinnedForTest(t testing.TB, s *supervisor, ctx context.Context, c supervise.Claim) (*supervise.Machine, bool, error) {
	t.Helper()
	m, release, created, err := s.Create(ctx, c)
	if err == nil {
		t.Cleanup(release)
	}
	return m, created, err
}
