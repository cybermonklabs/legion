package store

import (
	"context"
	"maps"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

func storedTaskID(t *testing.T, tx pgx.Tx, records record.Store, issue string, generation uint64, task string) record.TaskID {
	t.Helper()
	id, err := recordtest.TaskOf(t.Context(), tx, records, issue, generation, task)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// The idle view reads the running steps of the issue as the issue's own record reads them
// (record.Issue.Running): store and record import neither each other, so both read the one SQL of
// the running steps (pods.RunningColumn) and record.RunningOf reads the view's rows, and this holds
// the two to one answer. An issue whose two tasks stand at step 1 and at step 2 of `implementer
// checker` reads both steps in both; one whose task stands at step 2 reads the checker's in both,
// one at step 1 the implementer's, though it is a child of the issue at the checker's step, whose
// steps a read over its tree root would answer; one held from step 2, its task held there for the
// escalation, reads the checker's held in both; and an issue on the default plan of today's steps
// reads the one step of its phase in both. Each issue is seeded over its plan's rows
// (recordtest.SeedAt).
//
// The fault it catches is an idle view that reads one running step of several (its control: the
// view's read of the single row of one step, which fails on the issue of two tasks).
func TestTheIdleViewReadsEachRunningStep(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := context.Background()
	records := record.NewStore()
	givenAt := time.Date(2026, 11, 18, 0, 0, 0, 0, time.UTC)
	issue := func(key string, p phase.Phase) record.Issue {
		return record.Issue{Key: key, Tree: key, Project: "LEGION", Title: key, Phase: p, Generation: 1,
			Status: "in_progress", Rank: "A", LastDispatchSeq: 1,
			Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}
	}
	// planAt writes key's plan of one task for each of positions, a, b and on, each with the steps
	// `implementer checker` of agents of its own and running at its position.
	planAt := func(tx pgx.Tx, key string, positions ...int) error {
		project, err := claim.ProjectToken("LEGION")
		if err != nil {
			return err
		}
		owner, err := claim.NewToken(project, key, claim.RoleArchitect)
		if err != nil {
			return err
		}
		v := record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "plan-artifact",
			Source: record.PlanSourceOwner, GivenBy: owner, GivenAt: givenAt}
		var tasks []record.PlanTask
		var steps []record.PlanStep
		for i := range positions {
			task := string(rune('a' + i))
			tasks = append(tasks, record.PlanTask{Issue: key, Generation: 1, Task: task, PlanVersion: 1, BlockText: "Build the widget.", State: record.TaskWaiting})
			steps = append(steps,
				record.PlanStep{Issue: key, Generation: 1, Task: task, Position: 1, Role: "implementer", Type: "implementation", Agent: claim.Agent("implementer-" + task)},
				record.PlanStep{Issue: key, Generation: 1, Task: task, Position: 2, Role: "checker", Type: "testing", Agent: claim.Agent("checker-" + task)})
		}
		if err := records.PutPlan(ctx, tx, v, tasks, steps); err != nil {
			return err
		}
		stored, err := records.Plan(ctx, tx, key, 1)
		if err != nil {
			return err
		}
		for i, position := range positions {
			task, _ := stored.TaskOf(string(rune('a' + i)))
			if err := records.MoveTask(ctx, tx, task.ID, record.TaskPlace{Kind: record.PlaceStep, Position: position}, record.TaskRunning); err != nil {
				return err
			}
		}
		return nil
	}
	held := issue("LEGION-212", phase.Held)
	held.Hold = &record.Hold{From: phase.Step, Reason: record.HoldEscalated}
	child := issue("LEGION-209", phase.Implementing)
	child.Tree = "LEGION-208"
	if err := Transact(ctx, st.pool, func(ctx context.Context, tx pgx.Tx) error {
		for key, positions := range map[string][]int{"LEGION-208": {2}, "LEGION-209": {1}, "LEGION-211": {1, 2}, "LEGION-212": {2}} {
			if err := planAt(tx, key, positions...); err != nil {
				return err
			}
		}
		for _, seeded := range []record.Issue{issue("LEGION-208", phase.Step), child,
			issue("LEGION-210", phase.Implementing), issue("LEGION-211", phase.Implementing), held} {
			if _, err := recordtest.SeedAt(ctx, tx, records, seeded, seeded.Phase); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed the issues and their plans: %v", err)
	}

	steps := map[string]int{"LEGION-208": 1, "LEGION-209": 1, "LEGION-210": 1, "LEGION-211": 2, "LEGION-212": 1}
	for key, count := range steps {
		view := idleViewOf(t, st, key)
		var recorded *record.Issue
		if err := TransactWith(ctx, st.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			recorded, err = records.Issue(ctx, tx, key)
			return err
		}); err != nil || recorded == nil {
			t.Fatalf("read %s as the record does: %v", key, err)
		}
		viewed := record.IssueStanding(view.Issue, view.StepStanding).Running
		if !view.Found || !reflect.DeepEqual(viewed, recorded.Running) || len(viewed) != count {
			t.Errorf("%s: the idle view reads the running steps %+v and the issue's record %+v, want the same %d", key, viewed, recorded.Running, count)
		}
		if key == child.Key && (len(viewed) != 1 || viewed[0].Role != claim.RoleImplementer) {
			t.Errorf("%s, a child of an issue at the checker's step: the idle view reads %+v, want its own step, the implementer's", key, viewed)
		}
	}
}

// The idle view carries the claim of each open run of the issue (pods.IdleView.Runs), keyed by the
// role that works it (pods.RunRoleSQL, the role record.Run.Role reads), and the project it was
// read under, so the worker of a role is read from it as every reader reads it, the claim of the
// open run the role works: here key k's agent on step 2 of task a, which works the tester's step
// after its own run of a's first step ended, and another agent on b's first step, the
// implementer's. A role that works no open run, the reviewer, is absent from view.Runs; a reader of
// its worker then takes the role's own token (claim.NewToken), which this test does not read.
func TestTheIdleViewCarriesTheClaimOfEachOpenRun(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := context.Background()
	records := record.NewStore()
	const keyed, other = claim.Token("legion-legion-legion-208-k"), claim.Token("legion-legion-legion-208-implementer-b")
	at := time.Date(2026, 11, 18, 0, 0, 0, 0, time.UTC)
	start := func(tx pgx.Tx, task record.TaskID, position int, token claim.Token) (record.Run, error) {
		place := record.TaskPlace{Kind: record.PlaceStep, Position: position}
		return records.StartRun(ctx, tx, task, place, record.RunStart{Claim: token, StartedAt: at,
			Record: func(record.StepRef) record.StepRecord {
				return record.StepRecord{Task: task.String(), Step: position, Kind: record.PlaceStep, Agent: string(token), Generation: 1, StartedAt: &at}
			}})
	}
	if err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		root := record.Issue{Key: "LEGION-208", Tree: "LEGION-208", Project: "LEGION", Title: "root",
			Generation: 1, Status: "testing", Rank: "A", LastDispatchSeq: 1, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}
		owner, err := claim.NewToken("legion", "LEGION-208", claim.RoleArchitect)
		if err != nil {
			return err
		}
		v := record.PlanVersion{Issue: "LEGION-208", Generation: 1, Version: 1, ArtifactID: "plan-artifact",
			Source: record.PlanSourceOwner, GivenBy: owner, GivenAt: at}
		var tasks []record.PlanTask
		var steps []record.PlanStep
		for _, task := range []string{"a", "b"} {
			key := map[string]string{"a": "k"}[task]
			tasks = append(tasks, record.PlanTask{Issue: "LEGION-208", Generation: 1, Task: task, PlanVersion: 1, BlockText: "Build the widget.", State: record.TaskWaiting})
			steps = append(steps,
				record.PlanStep{Issue: "LEGION-208", Generation: 1, Task: task, Position: 1, Role: "implementer", Type: "implementation", AgentKey: key},
				record.PlanStep{Issue: "LEGION-208", Generation: 1, Task: task, Position: 2, Role: "tester", Type: "testing", AgentKey: key})
		}
		if err := records.PutPlan(ctx, tx, v, tasks, steps); err != nil {
			return err
		}
		stored, err := records.Plan(ctx, tx, "LEGION-208", 1)
		if err != nil {
			return err
		}
		a, _ := stored.TaskOf("a")
		b, _ := stored.TaskOf("b")
		for task, position := range map[record.TaskID]int{a.ID: 2, b.ID: 1} {
			if err := records.MoveTask(ctx, tx, task, record.TaskPlace{Kind: record.PlaceStep, Position: position}, record.TaskRunning); err != nil {
				return err
			}
		}
		first, err := start(tx, a.ID, 1, keyed)
		if err != nil {
			return err
		}
		if _, _, err := records.EndRun(ctx, tx, first.Ref, ""); err != nil {
			return err
		}
		if _, err := start(tx, a.ID, 2, keyed); err != nil {
			return err
		}
		if _, err = start(tx, b.ID, 1, other); err != nil {
			return err
		}
		// The issue is seeded over its plan of two tasks and their runs, which the seed leaves as
		// the test wrote them (recordtest.SeedAt).
		_, err = recordtest.SeedAt(ctx, tx, records, root, phase.Testing)
		return err
	}); err != nil {
		t.Fatalf("seed the issue, its plan and its runs: %v", err)
	}
	view := idleViewOf(t, st, "LEGION-208")
	want := map[claim.Role]claim.Token{claim.RoleTester: keyed, claim.RoleImplementer: other}
	if !view.Found || view.Project != "legion" || !maps.Equal(view.Runs, want) {
		t.Fatalf("the idle view of project %q carries the claims of the open runs %v, want %v under legion", view.Project, view.Runs, want)
	}
}
