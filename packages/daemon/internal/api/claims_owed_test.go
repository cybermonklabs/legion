package api

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func (c liveClaim) claimNow(t *testing.T) supervise.Claim {
	t.Helper()
	return machineOf(t, c).Claim()
}

func machineOf(t *testing.T, c liveClaim) *supervise.Machine {
	t.Helper()
	machine, ok := c.h.supervisor.Machine(c.token)
	if !ok {
		t.Fatalf("no machine for %s", c.token)
	}
	return machine
}

func positionOf(issue *record.Issue) completionPosition {
	return completionPosition{issue: issue, phase: issue.Phase, hold: issue.Hold}
}

func TestACompletionWorkerReadsOnlyItsGenerationsRun(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	for _, generation := range []uint64{1, 2} {
		t.Run(fmt.Sprintf("generation %d", generation), func(t *testing.T) {
			h, _, _ := newEntryHarness(t)
			keyed, err := claim.NewToken(testProject, key, claim.RoleImplementer)
			if err != nil {
				t.Fatal(err)
			}
			runsStep(t, h, key, "a", []claim.Role{claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer}, 2, keyed, 2)
			seedIssueAt(t, h, key, phase.Testing)
			want := keyed
			if generation == 2 {
				want, err = claim.NewToken(testProject, key, claim.RoleTester)
				if err != nil {
					t.Fatal(err)
				}
			}
			if err := store.Transact(h.ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				records := record.NewStore()
				issue, err := records.Issue(ctx, tx, key)
				if err != nil {
					return err
				}
				stored, err := records.Plan(ctx, tx, key, issue.Generation)
				if err != nil {
					return err
				}
				if generation == 2 {
					if err := records.CarryPlan(ctx, tx, key, issue.Generation, generation, true); err != nil {
						return err
					}
					issue.Generation = generation
					if err := records.PutStanding(ctx, tx, *issue, record.PhaseCopy{Phase: phase.Testing}); err != nil {
						return err
					}
					stored, err = records.Plan(ctx, tx, key, generation)
					if err != nil {
						return err
					}
				}
				entries, err := records.EntryRuns(ctx, tx, []string{key})
				if err != nil {
					return err
				}
				task := stored.Tasks[0]
				position := positionOf(issue)
				position.task, position.at, position.steps, position.merges, position.entries = task.Task, task.Place, stored.Steps[task.Task], true, entries
				if entry := position.roleEntry(claim.RoleTester); entry.Ref.Generation() != 1 || entry.Claim != keyed {
					t.Fatalf("the tester's entry at generation %d = %+v, want generation 1's run under %s", generation, entry, keyed)
				}
				got, err := position.stepWorker(testProject, claim.RoleTester)
				if err != nil {
					return err
				}
				if got != want {
					t.Fatalf("the checking step's worker = %s at generation %d, want %s", got, generation, want)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}
