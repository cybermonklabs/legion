package workflow

import (
	"context"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// heldRow is one row the outbox holds, decoded, with the issue it is queued on.
type heldRow struct {
	issue   string
	payload record.OutboxPayload
}

// queuedRows is every row the outbox holds, decoded, in the order they were written.
func queuedRows(t *testing.T, pool *pgxpool.Pool) []heldRow {
	t.Helper()
	queued, err := queuedSince(t.Context(), pool, 0)
	if err != nil {
		t.Fatalf("read the outbox: %v", err)
	}
	return queued
}

// startsOf is the index in queued of every start of role, in order.
func startsOf(queued []heldRow, role claim.Role) []int {
	var at []int
	for i, row := range queued {
		if start, ok := row.payload.(record.SuperviseRequest); ok && start.Op == "start" && start.Role == role {
			at = append(at, i)
		}
	}
	return at
}

// branchRowsOf is the index in queued of every row that creates an issue's branch, in order.
func branchRowsOf(queued []heldRow) []int {
	var at []int
	for i, row := range queued {
		if _, ok := row.payload.(record.IssueBranch); ok {
			at = append(at, i)
		}
	}
	return at
}

func prepareChildDesign(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) {
	t.Helper()
	issue := issueOf(t, pool, engine, key)
	factTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		return engine.PrepareChildDesign(ctx, tx, issue)
	})
}

// A new child's architect can design before the worker is given a slot. Its branch
// has to be queued before either agent, and the planner must wait for that architect's report.
func TestAChildsFirstPhaseStartQueuesItsArchitectBeforeItsPlanner(t *testing.T) {
	t.Parallel()
	t.Run("a child", func(t *testing.T) {
		pool := migratedPool(t)
		seedHeldTree(t, pool, record.DesignGate{Issue: "LEGION-208", ArtifactID: gateDoc, LatestVersion: 3, ApprovedVersion: new(3)})
		seedAdmittedChild(t, pool, "LEGION-209")

		engine := testEngine(config.DesignGateRootIssues, nil)
		prepareChildDesign(t, pool, engine, "LEGION-209")
		if got := phaseOf(t, pool, "LEGION-209"); got != phase.Admitted {
			t.Fatalf("the child = %s while its architect designs, want admitted", got)
		}
		assertOutboxKinds(t, pool, []string{"issue_branch", "supervise"})

		giveDesign(t, applyFactsRaw(t, pool, engine), "LEGION-209", 4)
		admissionPass(t, pool, engine)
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
		start := queued[architect[0]].payload.(record.SuperviseRequest)
		if start.Task == "" {
			t.Fatalf("the child's architect start = %#v; want a design task", start)
		}
		want := record.SuperviseRequest{Op: "start", Tree: "LEGION-208", Role: claim.RoleArchitect, Generation: 4, Task: start.Task}
		if !reflect.DeepEqual(start, want) {
			t.Fatalf("the child's architect start = %#v; want %#v with no phase, entry or slot mark", start, want)
		}
		if got := queued[planner[0]].payload.(record.SuperviseRequest); got.Tree != "LEGION-208" ||
			got.Generation != 4 || got.Phase != phase.Planning || got.Task == "" || !got.NeedsSlot {
			t.Fatalf("the planner's start = %#v; want the child's generation 4 planning task, waiting for its slot", got)
		}
	})

	for _, tc := range []struct {
		name       string
		generation uint64
	}{
		{"a queued start for the current generation", 4},
		{"a queued start for an earlier generation", 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			const root, child = "LEGION-208", "LEGION-209"
			seedHeldTree(t, pool, record.DesignGate{Issue: root, ArtifactID: gateDoc, LatestVersion: 3})
			seedAdmittedChild(t, pool, child)
			engine := testEngine(config.DesignGateRootIssues, nil)
			if tc.generation == 4 {
				prepareChildDesign(t, pool, engine, child)
			} else {
				seedOutboxRow(t, pool, child, record.SuperviseRequest{Op: "start", Tree: root, Role: claim.RoleArchitect, Generation: tc.generation})
			}
			admitted := issueOf(t, pool, engine, child)
			factTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
				return engine.StartFirstPhase(ctx, tx, admitted, nil)
			})

			queued := queuedRows(t, pool)
			var current []int
			for _, index := range startsOf(queued, claim.RoleArchitect) {
				if queued[index].payload.(record.SuperviseRequest).Generation == 4 {
					current = append(current, index)
				}
			}
			branch, planner := branchRowsOf(queued), startsOf(queued, claim.RolePlanner)
			if len(current) != 1 || len(branch) != 1 || len(planner) != 1 {
				t.Fatalf("branch rows %v, current architect starts %v, planner starts %v; want one of each", branch, current, planner)
			}
			if !(branch[0] < current[0] && current[0] < planner[0]) {
				t.Fatalf("want branch before architect before planner; outbox: %+v", queued)
			}
		})
	}

	t.Run("a root", func(t *testing.T) {
		pool := migratedPool(t)
		seedGatedTree(t, pool)
		seedGate(t, pool, record.DesignGate{Issue: gatedRoot, ArtifactID: gateDoc, LatestVersion: 4, ApprovedVersion: new(4)})

		engine := testEngine(config.DesignGateRootIssues, nil)
		giveDesign(t, applyFactsRaw(t, pool, engine), gatedRoot, 1)
		admissionPass(t, pool, engine)
		if got := phaseOf(t, pool, gatedRoot); got != phase.Planning {
			t.Fatalf("the root = %s once its owner completes the design and its gate is open, want planning", got)
		}
		queued := queuedRows(t, pool)
		if got := startsOf(queued, claim.RoleArchitect); len(got) != 0 {
			t.Fatalf("the root's first phase start queued architect starts at %v of %#v; want none", got, queued)
		}
		if branch, planner := branchRowsOf(queued), startsOf(queued, claim.RolePlanner); len(branch) != 1 || len(planner) != 1 || branch[0] >= planner[0] {
			t.Fatalf("the outbox holds branch rows at %v and planner starts at %v of %#v; want the root's branch row, then its planner's start",
				branch, planner, queued)
		}
	})
}

func TestChildDesignRestartsOnlyWhenItsArchitectNoLongerWorks(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		state   supervise.ClaimState
		by      supervise.SuspendSource
		serving uint64
		want    int
	}{
		{"parked by workflow", supervise.StateSuspended, supervise.SuspendedByDaemon, 3, 1},
		{"stopped by controller", supervise.StateSuspended, supervise.SuspendedByController, 3, 0},
		{"failed before reporting", supervise.StateFailed, "", 4, 1},
		{"retired before reporting", supervise.StateRetired, "", 4, 1},
		{"launch already in progress", supervise.StateLaunching, "", 0, 0},
		{"design already running", supervise.StateWorking, "", 4, 0},
		{"ready from the earlier generation", supervise.StateReady, "", 3, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const root, child = "LEGION-208", "LEGION-209"
			pool := migratedPool(t)
			seedHeldTree(t, pool, record.DesignGate{Issue: root, ArtifactID: gateDoc, LatestVersion: 3})
			seedAdmittedChild(t, pool, child)
			seedArchitectClaimIn(t, pool, root, child, 1, tc.state, tc.by)
			if _, err := pool.Exec(t.Context(), `update claims set serving_generation = $1 where issue = $2`, tc.serving, child); err != nil {
				t.Fatal(err)
			}
			engine := testEngine(config.DesignGateRootIssues, nil)

			prepareChildDesign(t, pool, engine, child)
			prepareChildDesign(t, pool, engine, child)

			queued := queuedRows(t, pool)
			branch, architect := branchRowsOf(queued), startsOf(queued, claim.RoleArchitect)
			if len(branch) != tc.want || len(architect) != tc.want {
				t.Fatalf("branch rows %v, architect starts %v; want %d of each", branch, architect, tc.want)
			}
			if got := startsOf(queued, claim.RolePlanner); len(got) != 0 {
				t.Fatalf("planner starts %v before the design report, want none", got)
			}
		})
	}
}
