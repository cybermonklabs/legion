package daemon

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// The first step needs the join result to know which branch to repair.
func TestAJoinThatConflictsIsInTheFirstStepsText(t *testing.T) {
	t.Parallel()
	rig := newTaskBranchRig(t, twoNeeds...)
	conflictingNeeds(t, rig)

	rig.run(t, "d")

	rows, err := rig.pool.Query(context.Background(), `select payload->>'task' from outbox
		where kind = 'supervise' and payload->>'op' = 'start' and payload->>'role' = 'tester' and payload->>'planTask' = 'd' and issue = $1`, taskBranchIssue.Key)
	var texts []string
	if err == nil {
		texts, err = pgx.CollectRows(rows, pgx.RowTo[string])
	}
	if err != nil || len(texts) != 1 {
		t.Fatalf("the tester starts for task d after its join = %q, %v; want one", texts, err)
	}
	for _, want := range []string{
		"GitHub could not join the work of task c into the join branch legion/LEGION-208.d.join",
		"repair that join on legion/LEGION-208.d.join",
		"git push --bookmark legion/LEGION-208.d.join",
	} {
		if !strings.Contains(texts[0], want) {
			t.Errorf("d's start = %q,\nwant it to hold %q", texts[0], want)
		}
	}
}
