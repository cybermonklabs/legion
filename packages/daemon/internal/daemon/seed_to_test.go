package daemon

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// seedPlace is a place seedTo takes an issue to: admitted (admittedPlace), a step of a task
// running (stepRunning) and a task at its owner's acceptance (ownerAcceptance). An old release's
// run is reached on a store of its own (seedOldRelease).
type seedPlace struct {
	task     string
	position int
	owner    bool
}

// admittedPlace is an issue admitted: its plan's tasks waiting at no act, or no plan rows.
var admittedPlace = seedPlace{}

// stepRunning is task running at its step at position, with that step's run open.
func stepRunning(task string, position int) seedPlace {
	return seedPlace{task: task, position: position}
}

// ownerAcceptance is task running at its owner's acceptance, the step of its line the owner works
// (stepplan.Agent.Owner, the step of role acceptance), with that step's run open under the claim of
// the issue's architect.
func ownerAcceptance(task string) seedPlace {
	return seedPlace{task: task, owner: true}
}

// String names where p takes an issue.
func (p seedPlace) String() string {
	switch {
	case p.task == "":
		return "admitted"
	case p.owner:
		return "task " + p.task + " at its owner's acceptance"
	}
	return fmt.Sprintf("task %s running at step %d", p.task, p.position)
}

// seedTo takes issue to where, in a transaction of its own on pool, through records, by the moves
// the daemon makes to reach it, and answers the issue as the store reads it back, failing t where a
// seed is refused (seedToIn).
func seedTo(t *testing.T, pool store.TxPool, records record.Store, issue record.Issue, where seedPlace) record.Issue {
	t.Helper()
	var seeded record.Issue
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		seeded, err = seedToIn(ctx, tx, records, issue, where)
		return err
	}); err != nil {
		t.Fatalf("seed %s at %s: %v", issue.Key, where, err)
	}
	return seeded
}

// seedToIn takes issue to where in tx, through records: admitted as admission records it
// (seedIssueAt), and otherwise the task of the plan the test wrote first at the issue's generation,
// or of the default plan its first step writes where it wrote none (seedIssueAt at planning), put
// at its place as the moves of its walk leave it (recordtest.SeedTaskAt), and the issue then
// written where the one function of where an issue stands puts it by the workflow's one writer
// (workflow.Engine.WriteIssue): a test never names the phase, which its rows give.
func seedToIn(ctx context.Context, tx pgx.Tx, records record.Store, issue record.Issue, where seedPlace) (record.Issue, error) {
	if where.task == "" {
		return seedIssueAt(ctx, tx, records, issue, phase.Admitted)
	}
	stored, err := records.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return record.Issue{}, err
	}
	if stored == nil {
		if _, err := seedIssueAt(ctx, tx, records, issue, phase.Planning); err != nil {
			return record.Issue{}, err
		}
		if stored, err = records.Plan(ctx, tx, issue.Key, issue.Generation); err != nil {
			return record.Issue{}, err
		}
	}
	place := record.TaskPlace{Kind: record.PlaceStep, Position: where.position}
	if where.owner {
		if place, err = ownerAcceptancePlace(stored, where.task); err != nil {
			return record.Issue{}, err
		}
	}
	if err := recordtest.SeedTaskAt(ctx, tx, records, issue, where.task, place); err != nil {
		return record.Issue{}, err
	}
	engine := workflow.New(records, workflow.Config{Project: issue.Project}, quietLogger())
	if err := engine.WriteIssue(ctx, tx, issue); err != nil {
		return record.Issue{}, err
	}
	written, err := records.Issue(ctx, tx, issue.Key)
	if err != nil || written == nil {
		return record.Issue{}, fmt.Errorf("read %s after its seed: %v (recorded %t)", issue.Key, err, written != nil)
	}
	return *written, nil
}

// ownerAcceptancePlace is the place of the step of task that its owner works in stored, the step of
// role acceptance, or why task has none.
func ownerAcceptancePlace(stored *record.StoredPlan, task string) (record.TaskPlace, error) {
	for _, step := range stored.Steps[task] {
		if (stepplan.Agent{Key: step.AgentKey}).Owner() {
			return record.TaskPlace{Kind: record.PlaceStep, Position: step.Position}, nil
		}
	}
	return record.TaskPlace{}, fmt.Errorf("task %s has no step its owner works", task)
}

// seedTo takes an issue to each named place by the moves that reach it, and the issue stands where
// its rows put it: admitted with no plan rows; the default plan's tester at its step, testing, with
// that step's run open under the tester's claim and every earlier step's run ended; the owner's
// acceptance, accepting, its run open under the architect's claim; and in a plan of two tasks,
// each task at its own step with its own run open, the issue at the earlier task's phase.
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
		where seedPlace
		at    phase.Phase
		open  record.StepPlace
		role  claim.Role
	}{
		{admittedPlace, phase.Admitted, record.StepPlace{}, ""},
		{stepRunning("default", 3), phase.Testing, record.StepPlace{Task: "default", Kind: record.PlaceStep, Place: 3}, claim.RoleTester},
		{ownerAcceptance("default"), phase.Accepting, record.StepPlace{Task: "default", Kind: record.PlaceStep, Place: 5}, claim.RoleArchitect},
	} {
		t.Run(tc.where.String(), func(t *testing.T) {
			t.Parallel()
			pool := isolatedOutboxPool(t)
			seeded := seedTo(t, pool, records, issue("LEGION-208"), tc.where)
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
		seedTo(t, pool, records, issue(key), stepRunning("b", 2))
		seeded := seedTo(t, pool, records, issue(key), stepRunning("a", 1))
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
