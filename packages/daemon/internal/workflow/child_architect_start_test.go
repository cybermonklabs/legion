package workflow

import (
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

type heldRow struct {
	issue   string
	payload record.OutboxPayload
}

func queuedRows(t *testing.T, pool *pgxpool.Pool) []heldRow {
	t.Helper()
	queued, err := queuedSince(t.Context(), pool, 0)
	if err != nil {
		t.Fatalf("read the outbox: %v", err)
	}
	return queued
}

func startsOf(queued []heldRow, role claim.Role) []int {
	var at []int
	for i, row := range queued {
		if start, ok := row.payload.(record.SuperviseRequest); ok && start.Op == "start" && start.Role == role {
			at = append(at, i)
		}
	}
	return at
}

func branchRowsOf(queued []heldRow) []int {
	var at []int
	for i, row := range queued {
		if _, ok := row.payload.(record.IssueBranch); ok {
			at = append(at, i)
		}
	}
	return at
}

func TestAChildsFirstPhaseStartQueuesItsArchitectBeforeItsPlanner(t *testing.T) {
	t.Parallel()
	t.Run("a child", func(t *testing.T) {
		pool := migratedPool(t)
		seedHeldTree(t, pool, record.DesignGate{Issue: "LEGION-208", ArtifactID: gateDoc, LatestVersion: 3, ApprovedVersion: new(3)})
		seedAdmittedChild(t, pool, "LEGION-209")

		admissionPass(t, pool, testEngine(config.DesignGateRootIssues, nil))
		if got := phaseOf(t, pool, "LEGION-209"); got != phase.Planning {
			t.Fatalf("the child = %s after the line reached it, want planning", got)
		}
		queued := queuedRows(t, pool)
		for _, row := range queued {
			if row.issue != "LEGION-209" {
				t.Fatalf("the first phase start queued %#v on %s; want every row on the child LEGION-209", row.payload, row.issue)
			}
		}
		branch, architect, planner := branchRowsOf(queued), startsOf(queued, claim.RoleArchitect), startsOf(queued, claim.RolePlanner)
		if len(branch) != 1 || len(architect) != 1 || len(planner) != 1 {
			t.Fatalf("the outbox holds branch rows at %v, architect starts at %v and planner starts at %v of %#v; want one of each",
				branch, architect, planner, queued)
		}
		if !(branch[0] < architect[0] && architect[0] < planner[0]) {
			t.Fatalf("the branch row is row %d, the architect's start row %d and the planner's start row %d of %#v; "+
				"want the branch row, then the architect's start, then the planner's", branch[0], architect[0], planner[0], queued)
		}
		want := record.SuperviseRequest{Op: "start", Tree: "LEGION-208", Role: claim.RoleArchitect, Generation: 4}
		if got := queued[architect[0]].payload; !reflect.DeepEqual(got, want) {
			t.Fatalf("the child's architect start = %#v; want the plain start %#v, with no phase, task, entry or slot mark", got, want)
		}
		if got := queued[planner[0]].payload.(record.SuperviseRequest); got.Phase != phase.Planning || got.Task == "" || !got.NeedsSlot {
			t.Fatalf("the planner's start = %#v; want the planning task, waiting for the child's slot", got)
		}
	})

	t.Run("a root", func(t *testing.T) {
		pool := migratedPool(t)
		seedGatedTree(t, pool)
		seedGate(t, pool, record.DesignGate{Issue: gatedRoot, ArtifactID: gateDoc, LatestVersion: 4, ApprovedVersion: new(4)})

		admissionPass(t, pool, testEngine(config.DesignGateRootIssues, nil))
		if got := phaseOf(t, pool, gatedRoot); got != phase.Planning {
			t.Fatalf("the root = %s once its gate is open, want planning", got)
		}
		queued := queuedRows(t, pool)
		if got := startsOf(queued, claim.RoleArchitect); len(got) != 0 {
			t.Fatalf("the root's first phase start queued architect starts at %v of %#v; want none", got, queued)
		}
		if branch, planner := branchRowsOf(queued), startsOf(queued, claim.RolePlanner); len(branch) != 1 || len(planner) != 1 || branch[0] > planner[0] {
			t.Fatalf("the outbox holds branch rows at %v and planner starts at %v of %#v; want the root's branch row, then its planner's start",
				branch, planner, queued)
		}
	})
}
