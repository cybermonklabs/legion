package dashboard

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// A publish waits for the dashboard assets' lock behind a prune, and a prune behind a publish,
// past the role's default statement_timeout, and each gives its transaction back the bound in
// force before, as every take of the advisory lock registry that waits does (advisorystore's
// lockwait.go): the boot ahead holds the lock through its whole transaction
// (storetest.RequireLockWaitsPastTheRolesDefault).
func TestTheDashboardsLockWaitsPastTheRolesDefault(t *testing.T) {
	// Not parallel: RequireLockWaitsPastTheRolesDefault runs every statement under 200 ms.
	storetest.RequireLockWaitsPastTheRolesDefault(t, storetest.Open(t), []storetest.LockWait{
		{Name: "a publish behind a prune (lockAssetsShared)", Hold: lockAssets, Wait: lockAssetsShared},
		{Name: "a prune behind a publish (lockAssets)", Hold: lockAssetsShared, Wait: lockAssets},
	})
}
