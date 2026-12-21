package daemon

import (
	"context"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// createPinnedForTest keeps a fixture's machine valid for the test's lifetime.
// Tests of eviction use Create directly and release their pins at the decision boundary.
func createPinnedForTest(t testing.TB, s *supervisor, ctx context.Context, c supervise.Claim, prompt string) (*supervise.Machine, bool, error) {
	t.Helper()
	m, release, created, err := s.Create(ctx, c, prompt)
	if err == nil {
		t.Cleanup(release)
	}
	return m, created, err
}
