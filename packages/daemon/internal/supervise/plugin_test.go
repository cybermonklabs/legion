package supervise

import (
	"context"

	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

// oweNextTask queues a task while the turn runs, so the claim owes work its process has not taken.
func (h *harness) oweNextTask() {
	h.t.Helper()
}

type refusableCheckLaunchStore struct {
	*memStore
	refuse bool
}

func (s *refusableCheckLaunchStore) CheckLaunch(ctx context.Context, c Claim) error {
	if s.refuse {
		return treelifecycle.ErrCleanupReserved
	}
	return s.memStore.CheckLaunch(ctx, c)
}
