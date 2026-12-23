package daemon

import (
	"context"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func createPinnedForTest(t testing.TB, s *supervisor, ctx context.Context, c supervise.Claim, prompt string) (*supervise.Machine, bool, error) {
	t.Helper()
	m, release, created, err := s.Create(ctx, c, prompt)
	if err == nil {
		t.Cleanup(release)
	}
	return m, created, err
}
