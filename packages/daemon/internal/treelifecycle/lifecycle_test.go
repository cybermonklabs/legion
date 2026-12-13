package treelifecycle

import (
	"context"
	"errors"
	"fmt"
	"testing"
)

func TestRefusesDistinguishesLifecycleBarriersFromUnreadableStore(t *testing.T) {
	t.Parallel()
	for _, err := range []error{ErrCleanupReserved, ErrLifecycleAbsent, ErrLifecycleClosed, ErrEpochStale, ErrEpochUnbound,
		staleEpochError{tree: "ACME-1", epoch: 1, current: 2}} {
		if !Refuses(fmt.Errorf("launch claim: %w", err)) {
			t.Errorf("Refuses(%v) = false", err)
		}
	}
	for _, err := range []error{nil, context.Canceled, context.DeadlineExceeded, errors.New("connection closed"), ErrAuthorityHeld} {
		if Refuses(err) {
			t.Errorf("Refuses(%v) = true", err)
		}
	}
	if err := CheckWork(context.Background(), nil, "acme", "ACME-1", 0); !errors.Is(err, ErrEpochUnbound) || !Refuses(err) {
		t.Fatalf("unbound CheckWork = %v, want a typed refusal before any database call", err)
	}
}
