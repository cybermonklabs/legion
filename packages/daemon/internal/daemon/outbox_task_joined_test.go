package daemon

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestAJoinThatConflictsIsInTheFirstStepsText(t *testing.T) {
	t.Parallel()
	rig := newTaskBranchRig(t, twoNeeds...)
	conflictingNeeds(t, rig)

	rig.run(t, "d")

	rows, err := rig.pool.Query(context.Background(), `select payload->>'task' from outbox
		where kind = 'supervise' and payload->>'op' = 'start' and payload->>'role' = 'implementer' and issue = $1 order by id`, taskBranchIssue.Key)
	var texts []string
	if err == nil {
		texts, err = pgx.CollectRows(rows, pgx.RowTo[string])
	}
	if err != nil || len(texts) != 1 {
		t.Fatalf("the implementer's starts of %s after the end of d's join = %q, %v; want d's one", taskBranchIssue.Key, texts, err)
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
