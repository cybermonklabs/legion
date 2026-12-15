package daemon

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/daemon/daemontest"
	"github.com/sjawhar/legion/daemon/internal/phase"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// daemontest.SeedTo takes an issue to each named place by the moves that reach it, and the issue
// stands where its rows put it: admitted with no plan rows; the default plan's tester at its step,
// testing, with that step's run open under the tester's claim and every earlier step's run ended;
// the owner's acceptance, accepting, its run open under the architect's claim; and in a plan of
// two tasks, each task at its own step with its own run open, the issue at the earlier task's
// phase.
func TestSeedToTakesAnIssueToEachNamedPlaceByItsMoves(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	records := record.NewStore()
	issue := func(key string) record.Issue {
		return record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
			Tree: key, Title: key, Generation: 1, Status: "in_progress", Rank: "U", LastDispatchSeq: 1}
	}
	openRuns := func(t *testing.T, pool *store.Pool, key string) map[record.StepPlace]claim.Token {
		t.Helper()
		runs := map[record.StepPlace]claim.Token{}
		if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			open, err := records.OpenRuns(ctx, tx, []string{key})
			for _, run := range open {
				runs[run.Ref.Place()] = run.Claim
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return runs
	}
	for _, tc := range []struct {
		where daemontest.Place
		at    phase.Phase
		open  record.StepPlace
		role  claim.Role
	}{
		{daemontest.Admitted, phase.Admitted, record.StepPlace{}, ""},
		{daemontest.StepRunning("default", 3), phase.Testing, record.StepPlace{Task: "default", Kind: record.PlaceStep, Place: 3}, claim.RoleTester},
		{daemontest.OwnerAcceptance("default"), phase.Accepting, record.StepPlace{Task: "default", Kind: record.PlaceStep, Place: 5}, claim.RoleArchitect},
	} {
		t.Run(tc.where.String(), func(t *testing.T) {
			t.Parallel()
			pool := isolatedOutboxPool(t)
			seeded := daemontest.SeedTo(t, pool, records, issue("LEGION-208"), tc.where)
			if seeded.Phase != tc.at {
				t.Fatalf("seeded at %s, the issue stands in %s, want %s", tc.where, seeded.Phase, tc.at)
			}
			runs := openRuns(t, pool, "LEGION-208")
			if tc.role == "" {
				if len(runs) != 0 {
					t.Fatalf("admitted, the issue has the open runs %v, want none", runs)
				}
				return
			}
			if len(runs) != 1 || runs[tc.open] != mustClaimToken(t, "LEGION-208", tc.role) {
				t.Fatalf("the open runs are %v, want one at %+v under the %s's claim", runs, tc.open, tc.role)
			}
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				for place := 1; place < tc.open.Place; place++ {
					run, found, err := records.LatestRun(ctx, tx, "LEGION-208", record.StepPlace{Task: "default", Kind: record.PlaceStep, Place: place})
					if err != nil {
						return err
					}
					if !found || run.Mark != record.RunEnded {
						return fmt.Errorf("step %d has the run %+v (found %t), want an ended one", place, run, found)
					}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}

	t.Run("two tasks", func(t *testing.T) {
		t.Parallel()
		pool := isolatedOutboxPool(t)
		key := "LEGION-209"
		if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			version := record.PlanVersion{Issue: key, Generation: 1, Version: 1, Source: record.PlanSourceOwner, ArtifactID: "plan",
				GivenBy: mustClaimToken(t, key, claim.RoleArchitect), GivenAt: time.Now().UTC()}
			var tasks []record.PlanTask
			var steps []record.PlanStep
			for _, task := range []string{"a", "b"} {
				tasks = append(tasks, record.PlanTask{Issue: key, Generation: 1, Task: task, PlanVersion: 1, BlockText: "Build " + task + ".",
					State: record.TaskWaiting})
				steps = append(steps,
					record.PlanStep{Issue: key, Generation: 1, Task: task, Position: 1, Role: "implementer", Type: stepplan.TypeImplementation},
					record.PlanStep{Issue: key, Generation: 1, Task: task, Position: 2, Role: "tester", Type: stepplan.TypeTesting})
			}
			tasks[1].Needs = []string{"a"}
			return records.PutPlan(ctx, tx, version, tasks, record.NameAgents(nil, nil, nil, steps))
		}); err != nil {
			t.Fatal(err)
		}
		daemontest.SeedTo(t, pool, records, issue(key), daemontest.StepRunning("b", 2))
		seeded := daemontest.SeedTo(t, pool, records, issue(key), daemontest.StepRunning("a", 1))
		if seeded.Phase != phase.Implementing {
			t.Fatalf("with a implementing and b testing the issue stands in %s, want implementing", seeded.Phase)
		}
		runs := openRuns(t, pool, key)
		places := make([]record.StepPlace, 0, len(runs))
		for place := range runs {
			places = append(places, place)
		}
		if len(runs) != 2 || !slices.Contains(places, record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: 1}) ||
			!slices.Contains(places, record.StepPlace{Task: "b", Kind: record.PlaceStep, Place: 2}) {
			t.Fatalf("the open runs are at %v, want a's step 1 and b's step 2", places)
		}
	})
}
