package daemon

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// statusOrderPairs is the asker pair each status-order test explores, by the test's name.
var statusOrderPairs = map[string][2]claim.Role{
	"TestEveryOrderOfStatusRequestsFromAPersonThenAPersonKeepsTheInitiatingRequest":            {record.RequesterPerson, record.RequesterPerson},
	"TestEveryOrderOfStatusRequestsFromTheArchitectTwiceKeepsTheInitiatingRequest":             {claim.RoleArchitect, claim.RoleArchitect},
	"TestEveryOrderOfStatusRequestsFromAPersonThenTheArchitectKeepsTheInitiatingRequest":       {record.RequesterPerson, claim.RoleArchitect},
	"TestEveryOrderOfStatusRequestsFromTheControllerThenAPersonKeepsTheInitiatingRequest":      {claim.RoleController, record.RequesterPerson},
	"TestEveryOrderOfStatusRequestsFromTheControllerTwiceKeepsTheInitiatingRequest":            {claim.RoleController, claim.RoleController},
	"TestEveryOrderOfStatusRequestsFromTheControllerThenTheArchitectKeepsTheInitiatingRequest": {claim.RoleController, claim.RoleArchitect},
	"TestEveryOrderOfStatusRequestsFromTheArchitectThenAPersonKeepsTheInitiatingRequest":       {claim.RoleArchitect, record.RequesterPerson},
	"TestEveryOrderOfStatusRequestsFromTheArchitectThenTheControllerKeepsTheInitiatingRequest": {claim.RoleArchitect, claim.RoleController},
	"TestEveryOrderOfStatusRequestsFromAPersonThenTheControllerKeepsTheInitiatingRequest":      {record.RequesterPerson, claim.RoleController},
}

// Eight of exploreStatusOrders' asker pairs live in the file that sorts last, so they join the end
// of daemon_test's list of tests. A test's shard is its place in that list, and tests added earlier
// in it would move every later test into another shard.

func TestEveryOrderOfStatusRequestsFromTheArchitectTwiceKeepsTheInitiatingRequest(t *testing.T) {
	t.Parallel()
	exploreStatusOrders(t)
}

func TestEveryOrderOfStatusRequestsFromAPersonThenTheArchitectKeepsTheInitiatingRequest(t *testing.T) {
	t.Parallel()
	exploreStatusOrders(t)
}

func TestEveryOrderOfStatusRequestsFromTheControllerThenAPersonKeepsTheInitiatingRequest(t *testing.T) {
	t.Parallel()
	exploreStatusOrders(t)
}

func TestEveryOrderOfStatusRequestsFromTheControllerTwiceKeepsTheInitiatingRequest(t *testing.T) {
	t.Parallel()
	exploreStatusOrders(t)
}

func TestEveryOrderOfStatusRequestsFromTheControllerThenTheArchitectKeepsTheInitiatingRequest(t *testing.T) {
	t.Parallel()
	exploreStatusOrders(t)
}

func TestEveryOrderOfStatusRequestsFromTheArchitectThenAPersonKeepsTheInitiatingRequest(t *testing.T) {
	t.Parallel()
	exploreStatusOrders(t)
}

func TestEveryOrderOfStatusRequestsFromTheArchitectThenTheControllerKeepsTheInitiatingRequest(t *testing.T) {
	t.Parallel()
	exploreStatusOrders(t)
}

func TestEveryOrderOfStatusRequestsFromAPersonThenTheControllerKeepsTheInitiatingRequest(t *testing.T) {
	t.Parallel()
	exploreStatusOrders(t)
}

func TestTheStatusOrderTestsExploreEveryPairOfTheThreeAskers(t *testing.T) {
	t.Parallel()
	askers := []claim.Role{record.RequesterPerson, claim.RoleController, claim.RoleArchitect}
	seen := map[[2]claim.Role]string{}
	for name, pair := range statusOrderPairs {
		if !slices.Contains(askers, pair[0]) || !slices.Contains(askers, pair[1]) {
			t.Errorf("%s explores %s then %s, not a pair of the 3 askers", name, pair[0], pair[1])
		}
		if other, ok := seen[pair]; ok {
			t.Errorf("%s and %s both explore %s then %s", other, name, pair[0], pair[1])
		}
		seen[pair] = name
	}
	if len(seen) != 9 {
		t.Fatalf("the status-order tests explore %d asker pairs, want every pair of the 3 askers: 9", len(seen))
	}
}
