//go:build testhooks

package cistore

import (
	"strconv"
	"testing"
	"time"
)

// A commit holds hundreds of runs of one workflow, and each write of its record asks which of them
// others replaced, once for each check name. So the looks at each suite may grow with the logarithm
// of the number of suites, and not with the number.
func TestTheSearchForReplacedRunsGrowsWithTheirNumberNotItsSquare(t *testing.T) {
	t.Parallel()
	const runs, most = 2_000, 32
	for _, tc := range []struct {
		name  string
		kind  actionsSuite
		least int
	}{
		{name: "no suite has ended", least: 2},
		{name: "runs that overlap, so that none replaces one", kind: actionsSuite{whole: true}, least: 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			suites, starts := map[string]actionsSuite{}, map[string]groupStarts{}
			for i := range runs {
				suite := tc.kind
				suite.path, suite.event, suite.began = "ci.yaml", "push", time.Unix(int64(i+1), 0)
				suites[strconv.Itoa(i)] = suite
				starts[strconv.Itoa(i)] = groupStarts{told: true, named: true, first: time.Unix(int64(i+1), 0), last: time.Unix(int64(i+1+runs), 0)}
			}
			looks := new(searchLooks)
			if replaced := replacedSuites(suites, starts, looks); len(replaced) != 0 {
				t.Fatalf("%d of %d suites are replaced, want none", len(replaced), runs)
			}
			if looks.looks < tc.least*runs || looks.looks > most*runs {
				t.Fatalf("the search took %d looks at %d suites, want %d to %d for each", looks.looks, runs, tc.least, most)
			}
		})
	}
}
