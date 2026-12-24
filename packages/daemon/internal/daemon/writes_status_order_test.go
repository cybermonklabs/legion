package daemon

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// Eight of exploreStatusOrders' asker pairs live in the file that sorts last, so they join the end
// of daemon_test's list of tests. A test's shard is its place in that list, and tests added earlier
// in it would move every later test into another shard.

func TestEveryOrderOfStatusRequestsFromAPersonThenTheControllerKeepsTheInitiatingRequest(t *testing.T) {
	t.Parallel()
	exploreStatusOrders(t, record.RequesterPerson, claim.RoleController)
}

func TestEveryOrderOfStatusRequestsFromAPersonThenTheArchitectKeepsTheInitiatingRequest(t *testing.T) {
	t.Parallel()
	exploreStatusOrders(t, record.RequesterPerson, claim.RoleArchitect)
}

func TestEveryOrderOfStatusRequestsFromTheControllerThenAPersonKeepsTheInitiatingRequest(t *testing.T) {
	t.Parallel()
	exploreStatusOrders(t, claim.RoleController, record.RequesterPerson)
}

func TestEveryOrderOfStatusRequestsFromTheControllerTwiceKeepsTheInitiatingRequest(t *testing.T) {
	t.Parallel()
	exploreStatusOrders(t, claim.RoleController, claim.RoleController)
}

func TestEveryOrderOfStatusRequestsFromTheControllerThenTheArchitectKeepsTheInitiatingRequest(t *testing.T) {
	t.Parallel()
	exploreStatusOrders(t, claim.RoleController, claim.RoleArchitect)
}

func TestEveryOrderOfStatusRequestsFromTheArchitectThenAPersonKeepsTheInitiatingRequest(t *testing.T) {
	t.Parallel()
	exploreStatusOrders(t, claim.RoleArchitect, record.RequesterPerson)
}

func TestEveryOrderOfStatusRequestsFromTheArchitectThenTheControllerKeepsTheInitiatingRequest(t *testing.T) {
	t.Parallel()
	exploreStatusOrders(t, claim.RoleArchitect, claim.RoleController)
}

func TestEveryOrderOfStatusRequestsFromTheArchitectTwiceKeepsTheInitiatingRequest(t *testing.T) {
	t.Parallel()
	exploreStatusOrders(t, claim.RoleArchitect, claim.RoleArchitect)
}
