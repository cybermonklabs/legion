package workflow

import (
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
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

func TestAChildsFirstPhaseStartQueuesItsArchitectBeforeItsPlanner(t *testing.T) {
	t.Parallel()
	t.Run("a child", func(t *testing.T) {
		pool := migratedPool(t)
		seedHeldTree(t, pool)
		seedAdmittedChild(t, pool, "LEGION-209")

		admissionPass(t, pool, testEngine(nil))
		if got := phaseOf(t, pool, "LEGION-209"); got != phase.Planning {
			t.Fatalf("the child = %s after the line reached it, want planning", got)
		}
		queued := queuedRows(t, pool)
		for _, row := range queued {
			if row.issue != "LEGION-209" {
				t.Fatalf("the first phase start queued %#v on %s; want every row on the child LEGION-209", row.payload, row.issue)
			}
		}
		architect, planner := startsOf(queued, claim.RoleArchitect), startsOf(queued, claim.RolePlanner)
		if len(architect) != 1 || len(planner) != 1 || architect[0] >= planner[0] {
			t.Fatalf("outbox starts: architect %v, planner %v; want one architect before one planner", architect, planner)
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
		seedIssue(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
			Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Admitted, Generation: 1, Status: "in_progress", Rank: "U",
			HandedOver: true, LastDispatchSeq: 1})
		seedSlot(t, pool, record.Slot{Issue: "LEGION-208", Index: 0, AdmittedAt: time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC)})
		seedArchitectClaim(t, pool, "LEGION-208")

		admissionPass(t, pool, testEngine(nil))
		if got := phaseOf(t, pool, "LEGION-208"); got != phase.Planning {
			t.Fatalf("the root = %s after the line reached it, want planning", got)
		}
		queued := queuedRows(t, pool)
		if got := startsOf(queued, claim.RoleArchitect); len(got) != 0 {
			t.Fatalf("the root's first phase start queued architect starts at %v of %#v; want none", got, queued)
		}
		if planner := startsOf(queued, claim.RolePlanner); len(planner) != 1 {
			t.Fatalf("the outbox holds planner starts at %v of %#v; want one", planner, queued)
		}
	})
}
