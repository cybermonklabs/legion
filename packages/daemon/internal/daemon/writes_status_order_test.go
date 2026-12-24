package daemon

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// statusOrderPart is the share of an asker pair's outcome matrix that one status-order test runs:
// each first outcome in first against each second outcome in second, nil standing for all five.
// rows is the count that share must hold, fixed here rather than taken from causalWriteOutcomes, so
// that a shorter outcome list fails the test instead of running fewer rows.
type statusOrderPart struct {
	askers        [2]claim.Role
	first, second []causalWriteOutcome
	rows          int
}

func (p statusOrderPart) matrix() [][2]causalWriteOutcome {
	var rows [][2]causalWriteOutcome
	for _, first := range causalWriteOutcomes {
		if p.first != nil && !slices.Contains(p.first, first) {
			continue
		}
		for _, second := range causalWriteOutcomes {
			if p.second == nil || slices.Contains(p.second, second) {
				rows = append(rows, [2]causalWriteOutcome{first, second})
			}
		}
	}
	return rows
}

var (
	landedOrRetried = []causalWriteOutcome{causalLanded, causalRetriedUnsent}
	refusedOrLost   = []causalWriteOutcome{causalRefused, causalLostCommitted, causalLostUnsent}
)

// statusOrderParts names the share each status-order test runs, by the test's name. A pair whose
// second asker is not the architect explores about three times its schedules, so it runs as six
// parts, the four rows where each write lands or is retried alone and the rest in two parts.
var statusOrderParts = map[string]statusOrderPart{
	"TestEveryOrderOfStatusRequestsFromTheArchitectTwiceKeepsTheInitiatingRequest":                                                                    {askers: [2]claim.Role{claim.RoleArchitect, claim.RoleArchitect}, first: nil, second: nil, rows: 25},
	"TestEveryOrderOfStatusRequestsFromAPersonThenTheArchitectKeepsTheInitiatingRequest":                                                              {askers: [2]claim.Role{record.RequesterPerson, claim.RoleArchitect}, first: nil, second: nil, rows: 25},
	"TestEveryOrderOfStatusRequestsFromTheControllerThenTheArchitectKeepsTheInitiatingRequest":                                                        {askers: [2]claim.Role{claim.RoleController, claim.RoleArchitect}, first: nil, second: nil, rows: 25},
	"TestEveryOrderOfStatusRequestsFromAPersonThenTheControllerKeepsTheInitiatingRequestWhenBothWritesLand":                                           {askers: [2]claim.Role{record.RequesterPerson, claim.RoleController}, first: []causalWriteOutcome{causalLanded}, second: []causalWriteOutcome{causalLanded}, rows: 1},
	"TestEveryOrderOfStatusRequestsFromAPersonThenTheControllerKeepsTheInitiatingRequestWhenTheFirstLandsAndTheSecondIsRetried":                       {askers: [2]claim.Role{record.RequesterPerson, claim.RoleController}, first: []causalWriteOutcome{causalLanded}, second: []causalWriteOutcome{causalRetriedUnsent}, rows: 1},
	"TestEveryOrderOfStatusRequestsFromAPersonThenTheControllerKeepsTheInitiatingRequestWhenTheFirstIsRetriedAndTheSecondLands":                       {askers: [2]claim.Role{record.RequesterPerson, claim.RoleController}, first: []causalWriteOutcome{causalRetriedUnsent}, second: []causalWriteOutcome{causalLanded}, rows: 1},
	"TestEveryOrderOfStatusRequestsFromAPersonThenTheControllerKeepsTheInitiatingRequestWhenBothWritesAreRetried":                                     {askers: [2]claim.Role{record.RequesterPerson, claim.RoleController}, first: []causalWriteOutcome{causalRetriedUnsent}, second: []causalWriteOutcome{causalRetriedUnsent}, rows: 1},
	"TestEveryOrderOfStatusRequestsFromAPersonThenTheControllerKeepsTheInitiatingRequestWhenTheFirstLandsOrIsRetriedAndTheSecondIsRefusedOrLost":      {askers: [2]claim.Role{record.RequesterPerson, claim.RoleController}, first: landedOrRetried, second: refusedOrLost, rows: 6},
	"TestEveryOrderOfStatusRequestsFromAPersonThenTheControllerKeepsTheInitiatingRequestWhenTheFirstIsRefusedOrLost":                                  {askers: [2]claim.Role{record.RequesterPerson, claim.RoleController}, first: refusedOrLost, second: nil, rows: 15},
	"TestEveryOrderOfStatusRequestsFromTheControllerThenAPersonKeepsTheInitiatingRequestWhenBothWritesLand":                                           {askers: [2]claim.Role{claim.RoleController, record.RequesterPerson}, first: []causalWriteOutcome{causalLanded}, second: []causalWriteOutcome{causalLanded}, rows: 1},
	"TestEveryOrderOfStatusRequestsFromTheControllerThenAPersonKeepsTheInitiatingRequestWhenTheFirstLandsAndTheSecondIsRetried":                       {askers: [2]claim.Role{claim.RoleController, record.RequesterPerson}, first: []causalWriteOutcome{causalLanded}, second: []causalWriteOutcome{causalRetriedUnsent}, rows: 1},
	"TestEveryOrderOfStatusRequestsFromTheControllerThenAPersonKeepsTheInitiatingRequestWhenTheFirstIsRetriedAndTheSecondLands":                       {askers: [2]claim.Role{claim.RoleController, record.RequesterPerson}, first: []causalWriteOutcome{causalRetriedUnsent}, second: []causalWriteOutcome{causalLanded}, rows: 1},
	"TestEveryOrderOfStatusRequestsFromTheControllerThenAPersonKeepsTheInitiatingRequestWhenBothWritesAreRetried":                                     {askers: [2]claim.Role{claim.RoleController, record.RequesterPerson}, first: []causalWriteOutcome{causalRetriedUnsent}, second: []causalWriteOutcome{causalRetriedUnsent}, rows: 1},
	"TestEveryOrderOfStatusRequestsFromTheControllerThenAPersonKeepsTheInitiatingRequestWhenTheFirstLandsOrIsRetriedAndTheSecondIsRefusedOrLost":      {askers: [2]claim.Role{claim.RoleController, record.RequesterPerson}, first: landedOrRetried, second: refusedOrLost, rows: 6},
	"TestEveryOrderOfStatusRequestsFromTheControllerThenAPersonKeepsTheInitiatingRequestWhenTheFirstIsRefusedOrLost":                                  {askers: [2]claim.Role{claim.RoleController, record.RequesterPerson}, first: refusedOrLost, second: nil, rows: 15},
	"TestEveryOrderOfStatusRequestsFromTheControllerTwiceKeepsTheInitiatingRequestWhenBothWritesLand":                                                 {askers: [2]claim.Role{claim.RoleController, claim.RoleController}, first: []causalWriteOutcome{causalLanded}, second: []causalWriteOutcome{causalLanded}, rows: 1},
	"TestEveryOrderOfStatusRequestsFromTheControllerTwiceKeepsTheInitiatingRequestWhenTheFirstLandsAndTheSecondIsRetried":                             {askers: [2]claim.Role{claim.RoleController, claim.RoleController}, first: []causalWriteOutcome{causalLanded}, second: []causalWriteOutcome{causalRetriedUnsent}, rows: 1},
	"TestEveryOrderOfStatusRequestsFromTheControllerTwiceKeepsTheInitiatingRequestWhenTheFirstIsRetriedAndTheSecondLands":                             {askers: [2]claim.Role{claim.RoleController, claim.RoleController}, first: []causalWriteOutcome{causalRetriedUnsent}, second: []causalWriteOutcome{causalLanded}, rows: 1},
	"TestEveryOrderOfStatusRequestsFromTheControllerTwiceKeepsTheInitiatingRequestWhenBothWritesAreRetried":                                           {askers: [2]claim.Role{claim.RoleController, claim.RoleController}, first: []causalWriteOutcome{causalRetriedUnsent}, second: []causalWriteOutcome{causalRetriedUnsent}, rows: 1},
	"TestEveryOrderOfStatusRequestsFromTheControllerTwiceKeepsTheInitiatingRequestWhenTheFirstLandsOrIsRetriedAndTheSecondIsRefusedOrLost":            {askers: [2]claim.Role{claim.RoleController, claim.RoleController}, first: landedOrRetried, second: refusedOrLost, rows: 6},
	"TestEveryOrderOfStatusRequestsFromTheControllerTwiceKeepsTheInitiatingRequestWhenTheFirstIsRefusedOrLost":                                        {askers: [2]claim.Role{claim.RoleController, claim.RoleController}, first: refusedOrLost, second: nil, rows: 15},
	"TestEveryOrderOfStatusRequestsFromTheArchitectThenAPersonKeepsTheInitiatingRequestWhenBothWritesLand":                                            {askers: [2]claim.Role{claim.RoleArchitect, record.RequesterPerson}, first: []causalWriteOutcome{causalLanded}, second: []causalWriteOutcome{causalLanded}, rows: 1},
	"TestEveryOrderOfStatusRequestsFromTheArchitectThenAPersonKeepsTheInitiatingRequestWhenTheFirstLandsAndTheSecondIsRetried":                        {askers: [2]claim.Role{claim.RoleArchitect, record.RequesterPerson}, first: []causalWriteOutcome{causalLanded}, second: []causalWriteOutcome{causalRetriedUnsent}, rows: 1},
	"TestEveryOrderOfStatusRequestsFromTheArchitectThenAPersonKeepsTheInitiatingRequestWhenTheFirstIsRetriedAndTheSecondLands":                        {askers: [2]claim.Role{claim.RoleArchitect, record.RequesterPerson}, first: []causalWriteOutcome{causalRetriedUnsent}, second: []causalWriteOutcome{causalLanded}, rows: 1},
	"TestEveryOrderOfStatusRequestsFromTheArchitectThenAPersonKeepsTheInitiatingRequestWhenBothWritesAreRetried":                                      {askers: [2]claim.Role{claim.RoleArchitect, record.RequesterPerson}, first: []causalWriteOutcome{causalRetriedUnsent}, second: []causalWriteOutcome{causalRetriedUnsent}, rows: 1},
	"TestEveryOrderOfStatusRequestsFromTheArchitectThenAPersonKeepsTheInitiatingRequestWhenTheFirstLandsOrIsRetriedAndTheSecondIsRefusedOrLost":       {askers: [2]claim.Role{claim.RoleArchitect, record.RequesterPerson}, first: landedOrRetried, second: refusedOrLost, rows: 6},
	"TestEveryOrderOfStatusRequestsFromTheArchitectThenAPersonKeepsTheInitiatingRequestWhenTheFirstIsRefusedOrLost":                                   {askers: [2]claim.Role{claim.RoleArchitect, record.RequesterPerson}, first: refusedOrLost, second: nil, rows: 15},
	"TestEveryOrderOfStatusRequestsFromTheArchitectThenTheControllerKeepsTheInitiatingRequestWhenBothWritesLand":                                      {askers: [2]claim.Role{claim.RoleArchitect, claim.RoleController}, first: []causalWriteOutcome{causalLanded}, second: []causalWriteOutcome{causalLanded}, rows: 1},
	"TestEveryOrderOfStatusRequestsFromTheArchitectThenTheControllerKeepsTheInitiatingRequestWhenTheFirstLandsAndTheSecondIsRetried":                  {askers: [2]claim.Role{claim.RoleArchitect, claim.RoleController}, first: []causalWriteOutcome{causalLanded}, second: []causalWriteOutcome{causalRetriedUnsent}, rows: 1},
	"TestEveryOrderOfStatusRequestsFromTheArchitectThenTheControllerKeepsTheInitiatingRequestWhenTheFirstIsRetriedAndTheSecondLands":                  {askers: [2]claim.Role{claim.RoleArchitect, claim.RoleController}, first: []causalWriteOutcome{causalRetriedUnsent}, second: []causalWriteOutcome{causalLanded}, rows: 1},
	"TestEveryOrderOfStatusRequestsFromTheArchitectThenTheControllerKeepsTheInitiatingRequestWhenBothWritesAreRetried":                                {askers: [2]claim.Role{claim.RoleArchitect, claim.RoleController}, first: []causalWriteOutcome{causalRetriedUnsent}, second: []causalWriteOutcome{causalRetriedUnsent}, rows: 1},
	"TestEveryOrderOfStatusRequestsFromTheArchitectThenTheControllerKeepsTheInitiatingRequestWhenTheFirstLandsOrIsRetriedAndTheSecondIsRefusedOrLost": {askers: [2]claim.Role{claim.RoleArchitect, claim.RoleController}, first: landedOrRetried, second: refusedOrLost, rows: 6},
	"TestEveryOrderOfStatusRequestsFromTheArchitectThenTheControllerKeepsTheInitiatingRequestWhenTheFirstIsRefusedOrLost":                             {askers: [2]claim.Role{claim.RoleArchitect, claim.RoleController}, first: refusedOrLost, second: nil, rows: 15},
	"TestEveryOrderOfStatusRequestsFromAPersonThenAPersonKeepsTheInitiatingRequestWhenBothWritesLand":                                                 {askers: [2]claim.Role{record.RequesterPerson, record.RequesterPerson}, first: []causalWriteOutcome{causalLanded}, second: []causalWriteOutcome{causalLanded}, rows: 1},
	"TestEveryOrderOfStatusRequestsFromAPersonThenAPersonKeepsTheInitiatingRequestWhenTheFirstLandsAndTheSecondIsRetried":                             {askers: [2]claim.Role{record.RequesterPerson, record.RequesterPerson}, first: []causalWriteOutcome{causalLanded}, second: []causalWriteOutcome{causalRetriedUnsent}, rows: 1},
	"TestEveryOrderOfStatusRequestsFromAPersonThenAPersonKeepsTheInitiatingRequestWhenTheFirstIsRetriedAndTheSecondLands":                             {askers: [2]claim.Role{record.RequesterPerson, record.RequesterPerson}, first: []causalWriteOutcome{causalRetriedUnsent}, second: []causalWriteOutcome{causalLanded}, rows: 1},
	"TestEveryOrderOfStatusRequestsFromAPersonThenAPersonKeepsTheInitiatingRequestWhenBothWritesAreRetried":                                           {askers: [2]claim.Role{record.RequesterPerson, record.RequesterPerson}, first: []causalWriteOutcome{causalRetriedUnsent}, second: []causalWriteOutcome{causalRetriedUnsent}, rows: 1},
	"TestEveryOrderOfStatusRequestsFromAPersonThenAPersonKeepsTheInitiatingRequestWhenTheFirstLandsOrIsRetriedAndTheSecondIsRefusedOrLost":            {askers: [2]claim.Role{record.RequesterPerson, record.RequesterPerson}, first: landedOrRetried, second: refusedOrLost, rows: 6},
	"TestEveryOrderOfStatusRequestsFromAPersonThenAPersonKeepsTheInitiatingRequestWhenTheFirstIsRefusedOrLost":                                        {askers: [2]claim.Role{record.RequesterPerson, record.RequesterPerson}, first: refusedOrLost, second: nil, rows: 15},
}

// The status-order tests other than the first live in the file that sorts last, so they join the
// end of daemon_test's list of tests. A test's shard is its place in that list, and tests added
// earlier in it would move every later test into another shard. Each test here therefore lands in
// a shard of its own, one after another in declaration order: the parts with the most schedules in
// a row are declared where their shards' slowest tests are lightest, and the lightest beside the
// slowest.

func TestEveryOrderOfStatusRequestsFromTheArchitectThenTheControllerKeepsTheInitiatingRequestWhenBothWritesLand(t *testing.T) {
	t.Parallel()
	exploreStatusOrders(t)
}

func TestEveryOrderOfStatusRequestsFromAPersonThenAPersonKeepsTheInitiatingRequestWhenBothWritesAreRetried(t *testing.T) {
	t.Parallel()
	exploreStatusOrders(t)
}

func TestEveryOrderOfStatusRequestsFromTheArchitectThenAPersonKeepsTheInitiatingRequestWhenTheFirstLandsAndTheSecondIsRetried(t *testing.T) {
	t.Parallel()
	exploreStatusOrders(t)
}

func TestEveryOrderOfStatusRequestsFromTheControllerThenAPersonKeepsTheInitiatingRequestWhenBothWritesAreRetried(t *testing.T) {
	t.Parallel()
	exploreStatusOrders(t)
}

func TestEveryOrderOfStatusRequestsFromAPersonThenAPersonKeepsTheInitiatingRequestWhenTheFirstLandsOrIsRetriedAndTheSecondIsRefusedOrLost(t *testing.T) {
	t.Parallel()
	exploreStatusOrders(t)
}

func TestEveryOrderOfStatusRequestsFromTheControllerTwiceKeepsTheInitiatingRequestWhenTheFirstIsRetriedAndTheSecondLands(t *testing.T) {
	t.Parallel()
	exploreStatusOrders(t)
}

func TestEveryOrderOfStatusRequestsFromTheControllerTwiceKeepsTheInitiatingRequestWhenBothWritesLand(t *testing.T) {
	t.Parallel()
	exploreStatusOrders(t)
}

func TestEveryOrderOfStatusRequestsFromTheControllerTwiceKeepsTheInitiatingRequestWhenTheFirstIsRefusedOrLost(t *testing.T) {
	t.Parallel()
	exploreStatusOrders(t)
}

func TestEveryOrderOfStatusRequestsFromAPersonThenTheControllerKeepsTheInitiatingRequestWhenTheFirstLandsOrIsRetriedAndTheSecondIsRefusedOrLost(t *testing.T) {
	t.Parallel()
	exploreStatusOrders(t)
}

func TestEveryOrderOfStatusRequestsFromTheArchitectThenTheControllerKeepsTheInitiatingRequestWhenTheFirstLandsAndTheSecondIsRetried(t *testing.T) {
	t.Parallel()
	exploreStatusOrders(t)
}

func TestEveryOrderOfStatusRequestsFromAPersonThenAPersonKeepsTheInitiatingRequestWhenTheFirstIsRefusedOrLost(t *testing.T) {
	t.Parallel()
	exploreStatusOrders(t)
}

func TestEveryOrderOfStatusRequestsFromTheArchitectThenTheControllerKeepsTheInitiatingRequestWhenTheFirstLandsOrIsRetriedAndTheSecondIsRefusedOrLost(t *testing.T) {
	t.Parallel()
	exploreStatusOrders(t)
}

func TestEveryOrderOfStatusRequestsFromTheArchitectThenAPersonKeepsTheInitiatingRequestWhenTheFirstLandsOrIsRetriedAndTheSecondIsRefusedOrLost(t *testing.T) {
	t.Parallel()
	exploreStatusOrders(t)
}

func TestEveryOrderOfStatusRequestsFromTheArchitectThenAPersonKeepsTheInitiatingRequestWhenTheFirstIsRefusedOrLost(t *testing.T) {
	t.Parallel()
	exploreStatusOrders(t)
}

func TestEveryOrderOfStatusRequestsFromTheControllerThenAPersonKeepsTheInitiatingRequestWhenTheFirstLandsAndTheSecondIsRetried(t *testing.T) {
	t.Parallel()
	exploreStatusOrders(t)
}

func TestEveryOrderOfStatusRequestsFromTheArchitectThenTheControllerKeepsTheInitiatingRequestWhenBothWritesAreRetried(t *testing.T) {
	t.Parallel()
	exploreStatusOrders(t)
}

func TestEveryOrderOfStatusRequestsFromTheArchitectThenTheControllerKeepsTheInitiatingRequestWhenTheFirstIsRetriedAndTheSecondLands(t *testing.T) {
	t.Parallel()
	exploreStatusOrders(t)
}

func TestEveryOrderOfStatusRequestsFromAPersonThenTheControllerKeepsTheInitiatingRequestWhenTheFirstIsRetriedAndTheSecondLands(t *testing.T) {
	t.Parallel()
	exploreStatusOrders(t)
}

func TestEveryOrderOfStatusRequestsFromTheArchitectTwiceKeepsTheInitiatingRequest(t *testing.T) {
	t.Parallel()
	exploreStatusOrders(t)
}

func TestEveryOrderOfStatusRequestsFromTheArchitectThenTheControllerKeepsTheInitiatingRequestWhenTheFirstIsRefusedOrLost(t *testing.T) {
	t.Parallel()
	exploreStatusOrders(t)
}

func TestEveryOrderOfStatusRequestsFromAPersonThenTheControllerKeepsTheInitiatingRequestWhenTheFirstIsRefusedOrLost(t *testing.T) {
	t.Parallel()
	exploreStatusOrders(t)
}

func TestTheStatusOrderTestsExploreEveryPairOfTheThreeAskers(t *testing.T) {
	t.Parallel()
	askers := []claim.Role{record.RequesterPerson, claim.RoleController, claim.RoleArchitect}
	type cell struct {
		askers   [2]claim.Role
		outcomes [2]causalWriteOutcome
	}
	ran := map[cell]string{}
	rows := map[[2]claim.Role]int{}
	for name, part := range statusOrderParts {
		if !slices.Contains(askers, part.askers[0]) || !slices.Contains(askers, part.askers[1]) {
			t.Errorf("%s explores %s then %s, not a pair of the 3 askers", name, part.askers[0], part.askers[1])
		}
		rows[part.askers] += part.rows
		for _, outcomes := range part.matrix() {
			at := cell{part.askers, outcomes}
			if other, ok := ran[at]; ok {
				t.Errorf("%s and %s both run %s then %s with %s then %s", other, name, part.askers[0], part.askers[1], outcomes[0], outcomes[1])
			}
			ran[at] = name
		}
	}
	if len(rows) != 9 {
		t.Errorf("the status-order tests explore %d asker pairs, want every pair of the 3 askers: 9", len(rows))
	}
	for pair, n := range rows {
		if n != 25 {
			t.Errorf("the tests of %s then %s hold %d rows, want every pair of the 5 outcomes: 25", pair[0], pair[1], n)
		}
	}
	if len(ran) != 225 {
		t.Errorf("the status-order tests run %d rows, want every pair of the 3 askers and the 5 outcomes: 225", len(ran))
	}
}

func TestEveryOrderOfStatusRequestsFromAPersonThenTheControllerKeepsTheInitiatingRequestWhenTheFirstLandsAndTheSecondIsRetried(t *testing.T) {
	t.Parallel()
	exploreStatusOrders(t)
}

func TestEveryOrderOfStatusRequestsFromAPersonThenTheControllerKeepsTheInitiatingRequestWhenBothWritesAreRetried(t *testing.T) {
	t.Parallel()
	exploreStatusOrders(t)
}

func TestEveryOrderOfStatusRequestsFromTheControllerTwiceKeepsTheInitiatingRequestWhenBothWritesAreRetried(t *testing.T) {
	t.Parallel()
	exploreStatusOrders(t)
}

func TestEveryOrderOfStatusRequestsFromTheArchitectThenAPersonKeepsTheInitiatingRequestWhenTheFirstIsRetriedAndTheSecondLands(t *testing.T) {
	t.Parallel()
	exploreStatusOrders(t)
}

func TestEveryOrderOfStatusRequestsFromAPersonThenTheControllerKeepsTheInitiatingRequestWhenBothWritesLand(t *testing.T) {
	t.Parallel()
	exploreStatusOrders(t)
}

func TestEveryOrderOfStatusRequestsFromAPersonThenTheArchitectKeepsTheInitiatingRequest(t *testing.T) {
	t.Parallel()
	exploreStatusOrders(t)
}

func TestEveryOrderOfStatusRequestsFromAPersonThenAPersonKeepsTheInitiatingRequestWhenTheFirstIsRetriedAndTheSecondLands(t *testing.T) {
	t.Parallel()
	exploreStatusOrders(t)
}

func TestEveryOrderOfStatusRequestsFromTheControllerThenAPersonKeepsTheInitiatingRequestWhenTheFirstIsRetriedAndTheSecondLands(t *testing.T) {
	t.Parallel()
	exploreStatusOrders(t)
}

func TestEveryOrderOfStatusRequestsFromTheControllerThenAPersonKeepsTheInitiatingRequestWhenTheFirstLandsOrIsRetriedAndTheSecondIsRefusedOrLost(t *testing.T) {
	t.Parallel()
	exploreStatusOrders(t)
}

func TestEveryOrderOfStatusRequestsFromTheControllerThenTheArchitectKeepsTheInitiatingRequest(t *testing.T) {
	t.Parallel()
	exploreStatusOrders(t)
}

func TestEveryOrderOfStatusRequestsFromTheArchitectThenAPersonKeepsTheInitiatingRequestWhenBothWritesAreRetried(t *testing.T) {
	t.Parallel()
	exploreStatusOrders(t)
}

func TestEveryOrderOfStatusRequestsFromAPersonThenAPersonKeepsTheInitiatingRequestWhenTheFirstLandsAndTheSecondIsRetried(t *testing.T) {
	t.Parallel()
	exploreStatusOrders(t)
}

func TestEveryOrderOfStatusRequestsFromTheControllerTwiceKeepsTheInitiatingRequestWhenTheFirstLandsAndTheSecondIsRetried(t *testing.T) {
	t.Parallel()
	exploreStatusOrders(t)
}

func TestEveryOrderOfStatusRequestsFromTheControllerThenAPersonKeepsTheInitiatingRequestWhenBothWritesLand(t *testing.T) {
	t.Parallel()
	exploreStatusOrders(t)
}

func TestEveryOrderOfStatusRequestsFromTheControllerTwiceKeepsTheInitiatingRequestWhenTheFirstLandsOrIsRetriedAndTheSecondIsRefusedOrLost(t *testing.T) {
	t.Parallel()
	exploreStatusOrders(t)
}

func TestEveryOrderOfStatusRequestsFromTheArchitectThenAPersonKeepsTheInitiatingRequestWhenBothWritesLand(t *testing.T) {
	t.Parallel()
	exploreStatusOrders(t)
}

func TestEveryOrderOfStatusRequestsFromTheControllerThenAPersonKeepsTheInitiatingRequestWhenTheFirstIsRefusedOrLost(t *testing.T) {
	t.Parallel()
	exploreStatusOrders(t)
}
