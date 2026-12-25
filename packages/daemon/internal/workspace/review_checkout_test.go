package workspace

import (
	"errors"
	"testing"
)

func TestReviewCheckoutWithoutBaseChecksTheRequestedHead(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	h := newReviewHistoryFixture(t, 3, 1)
	const absent = "a6556a2093badd9eee77e576d963b90da81e0127"
	t.Run("available head", func(t *testing.T) {
		if err := PrepareReviewObjects(ctx, h.run, h.ws.Dir, "", h.head, h.originRead()); err != nil {
			t.Fatal(err)
		}
		if _, err := h.fixture.Try(h.ws.Clone, h.git, "cat-file", "-e", h.head+"^{commit}"); err != nil {
			t.Fatalf("the requested commit was not materialized: %v", err)
		}
		if got := h.fixture.Run(h.ws.Dir, h.git, "rev-parse", "HEAD"); got != h.tip {
			t.Fatalf("the checkout-only preflight moved the working copy from %s to %s", h.tip, got)
		}
	})
	t.Run("missing head", func(t *testing.T) {
		var mismatch interface{ CheckoutMismatchRevision() string }
		err := PrepareReviewObjects(ctx, h.run, h.ws.Dir, "", absent, h.originRead())
		if !errors.As(err, &mismatch) || mismatch.CheckoutMismatchRevision() != absent {
			t.Fatalf("preparing unavailable head = %v, want a typed mismatch naming %s", err, absent)
		}
	})
	t.Run("branch label is not a base commit", func(t *testing.T) {
		var mismatch interface{ CheckoutMismatchRevision() string }
		err := PrepareReviewObjects(ctx, h.run, h.ws.Dir, "main", absent, h.originRead())
		if err == nil || errors.As(err, &mismatch) {
			t.Fatalf("preparing a branch-label base returned %v, want a base error with no checkout mismatch", err)
		}
	})
	t.Run("missing base is not a missing checkout", func(t *testing.T) {
		var mismatch interface{ CheckoutMismatchRevision() string }
		err := PrepareReviewObjects(ctx, h.run, h.ws.Dir, absent, h.head, h.originRead())
		if err == nil || errors.As(err, &mismatch) {
			t.Fatalf("preparing an unavailable base returned %v, want a base error with no checkout mismatch", err)
		}
	})
}
