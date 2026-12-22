package daemon

import (
	"context"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// createPinnedForTest keeps a fixture's machine valid for the test's lifetime.
// Tests of eviction use Create directly and release their pins at the decision boundary.
// A claim built with an activity report has it written through the store's report write
// (PutClaimActivity) where the store has one, since such a store keeps a report only there: a
// row's first claim write holds none, as the store's putClaim keeps it.
func createPinnedForTest(t testing.TB, s *supervisor, ctx context.Context, c supervise.Claim, prompt string) (*supervise.Machine, bool, error) {
	t.Helper()
	m, release, created, err := s.Create(ctx, c, prompt)
	if err == nil {
		t.Cleanup(release)
	}
	if err != nil || c.ActivityAt.IsZero() {
		return m, created, err
	}
	reports, ok := s.deps.Store.(interface {
		PutClaimActivity(context.Context, claim.Token, uint64, claim.SessionActivity) (bool, error)
	})
	if !ok {
		return m, created, err
	}
	report := claim.SessionActivity{At: c.ActivityAt, BackgroundWork: claim.BackgroundWork{Running: c.ActivityBackground, Kinds: c.ActivityKinds}}
	if known, putErr := reports.PutClaimActivity(ctx, c.Token, c.Generation, report); putErr != nil || !known {
		t.Fatalf("write the activity report of %s at generation %d: known %v, %v", c.Token, c.Generation, known, putErr)
	}
	return m, created, err
}
