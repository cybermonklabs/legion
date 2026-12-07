package store

import (
	"context"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The idle view reads the running steps of the issue as the issue's own record reads them
// (record.Issue.Running): store and record import neither each other, so both read the one SQL of
// the running steps (pods.RunningColumn) and record.RunningOf reads the view's rows, and this holds
// the two to one answer. An issue whose two tasks stand at step 1 and at step 2 of `implementer
// checker` reads both steps in both; one whose task stands at step 2 reads the checker's in both,
// one at step 1 the implementer's, though it is a child of the issue at the checker's step, whose
// steps a read over its tree root would answer; one held from step 2, its task running under the
// issue's hold, reads the checker's held in both; and an issue with no plan rows reads the one
// step of its phase in both.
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
		for i, position := range positions {
			if err := records.MoveTask(ctx, tx, key, 1, string(rune('a'+i)), record.TaskPlace{Kind: record.PlaceStep, Position: position}, record.TaskRunning); err != nil {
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
		for _, seeded := range []record.Issue{issue("LEGION-208", phase.Step), child,
			issue("LEGION-210", phase.Implementing), issue("LEGION-211", phase.Implementing), held} {
			if err := records.PutIssue(ctx, tx, seeded); err != nil {
				return err
			}
		}
		for key, positions := range map[string][]int{"LEGION-208": {2}, "LEGION-209": {1}, "LEGION-211": {1, 2}, "LEGION-212": {2}} {
			if err := planAt(tx, key, positions...); err != nil {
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

// The idle view carries every phases row as the record holds it (pods.IdleView.Phases), including
// its role, claim, task, place and entry, and the project it was read under. record.WorkerClaim
// reads a role's worker from those rows: here the tester's row names key a's agent on step 2,
// which works the tester's step, and the implementer's names another agent with no step, so the
// implementer's worker is the role's own token.
func TestTheIdleViewCarriesEachRolesPhasesRow(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := context.Background()
	records := record.NewStore()
	const keyed, stepless = claim.Token("legion-legion-legion-208-implementer"), claim.Token("legion-legion-legion-208-implementer-2")
	if err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutIssue(ctx, tx, record.Issue{Key: "LEGION-208", Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Testing,
			Generation: 1, Status: "testing", Rank: "A", LastDispatchSeq: 1, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}); err != nil {
			return err
		}
		if err := records.PutPhase(ctx, tx, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleTester, Claim: keyed, StepTask: "a", StepPlace: 2, Entry: 1}); err != nil {
			return err
		}
		return records.PutPhase(ctx, tx, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: stepless})
	}); err != nil {
		t.Fatalf("seed the issue and its rows: %v", err)
	}
	view := idleViewOf(t, st, "LEGION-208")
	want := []pods.IdlePhase{
		{Role: claim.RoleImplementer, Claim: stepless},
		{Role: claim.RoleTester, Claim: keyed, StepTask: "a", StepPlace: 2, Entry: 1},
	}
	if !view.Found || view.Project != "legion" || !slices.Equal(view.Phases, want) {
		t.Fatalf("the idle view of project %q carries the phases rows %v, want %v under legion", view.Project, view.Phases, want)
	}
	rows := idlePhaseRows(view)
	for role, worker := range map[claim.Role]claim.Token{claim.RoleTester: keyed, claim.RoleImplementer: "legion-legion-legion-208-implementer"} {
		got, err := record.WorkerClaim(view.Project, view.Issue, role, rows)
		if err != nil || got != worker {
			t.Errorf("the %s's worker read from the idle view = %q, %v; want %s", role, got, err, worker)
		}
	}
}

// A running step's older phases row remains authoritative even after another task, or another
// place of the same task, raises the role's entry. The role's worker now is the newer row's claim,
// while StepWorkerOfRunning must still read the older step's numbered claim, not the agent now
// named by the plan. Keeping only the role's newest row would lose that claim.
func TestTheIdleViewKeepsAnOlderStepsOwnRowBesideANewerSibling(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	const own, sibling = claim.Token("legion-legion-legion-208-implementer-2"), claim.Token("legion-legion-legion-208-implementer-3")
	for _, tc := range []struct {
		name string
		task string
	}{
		{name: "a newer row of another task", task: "b"},
		{name: "a newer row of another place of the same task", task: "a"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := migratedStore(t)
			ctx := context.Background()
			records := record.NewStore()
			older := pods.IdlePhase{Role: claim.RoleImplementer, Claim: own, StepTask: "a", StepPlace: 2, Entry: 7}
			newer := pods.IdlePhase{Role: claim.RoleImplementer, Claim: sibling, StepTask: tc.task, StepPlace: 1, Entry: 8}
			if err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				if err := records.PutIssue(ctx, tx, record.Issue{Key: key, Tree: key, Project: "LEGION", Title: "root", Phase: phase.Step,
					Generation: 1, Status: "in_progress", Rank: "A", LastDispatchSeq: 1,
					Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}); err != nil {
					return err
				}
				version := record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "plan-artifact",
					Source: record.PlanSourceOwner, GivenBy: "legion-legion-legion-208-architect",
					GivenAt: time.Date(2026, 11, 18, 0, 0, 0, 0, time.UTC)}
				tasks := []record.PlanTask{
					{Issue: key, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Build a.", State: record.TaskWaiting},
					{Issue: key, Generation: 1, Task: "b", PlanVersion: 1, BlockText: "Build b.", State: record.TaskWaiting},
				}
				steps := []record.PlanStep{
					{Issue: key, Generation: 1, Task: "a", Position: 1, Role: "implementer", Type: "implementation", Agent: "impl-a"},
					{Issue: key, Generation: 1, Task: "a", Position: 2, Role: "implementer", Type: "implementation", Agent: "impl-a"},
					{Issue: key, Generation: 1, Task: "b", Position: 1, Role: "implementer", Type: "implementation", Agent: "impl-b"},
				}
				if err := records.PutPlan(ctx, tx, version, tasks, steps); err != nil {
					return err
				}
				for task, position := range map[string]int{"a": 2, "b": 1} {
					if err := records.MoveTask(ctx, tx, key, 1, task, record.TaskPlace{Kind: record.PlaceStep, Position: position}, record.TaskRunning); err != nil {
						return err
					}
				}
				for _, row := range []pods.IdlePhase{older, newer} {
					if err := records.PutPhase(ctx, tx, record.PhaseRow{Issue: key, Role: row.Role, Claim: row.Claim,
						StepTask: row.StepTask, StepPlace: row.StepPlace, Entry: row.Entry}); err != nil {
						return err
					}
				}
				return nil
			}); err != nil {
				t.Fatalf("seed the plan and both phases rows: %v", err)
			}

			view := idleViewOf(t, st, key)
			want := []pods.IdlePhase{newer, older}
			if !slices.Equal(view.Phases, want) {
				t.Fatalf("the idle view carries %+v, want every row in entry order: %+v", view.Phases, want)
			}
			rows := idlePhaseRows(view)
			now := record.PhaseRowOf(rows, claim.RoleImplementer)
			if now.Claim != sibling || now.StepTask != tc.task || now.StepPlace != 1 || now.Entry != 8 {
				t.Fatalf("the role's row now = %+v, want the newer sibling's row %+v", now, newer)
			}
			if worker, err := record.WorkerClaim(view.Project, view.Issue, claim.RoleImplementer, rows); err != nil || worker != sibling {
				t.Fatalf("the role's worker now = %q, %v; want %q", worker, err, sibling)
			}
			running := record.IssueStanding(view.Issue, view.StepStanding).Running
			if !view.Planned || len(running) != 2 || running[0].Task != "a" || running[0].Place.Position != 2 {
				t.Fatalf("the idle view's running steps = %+v, want task a at step 2 beside task b", running)
			}
			step := running[0]
			row, found := record.StepRowOf(rows, step.Role, step.Task, step.Place.Position)
			if found != record.RowOfTheStep || row.Claim != own || row.Entry != 7 {
				t.Fatalf("the running step's own row = %+v, %v; want the older row %+v", row, found, older)
			}
			if worker, err := record.StepWorkerOfRunning(view.Project, view.Issue, step, rows); err != nil || worker != own {
				t.Fatalf("the running step's worker = %q, %v; want its own row's numbered claim %q", worker, err, own)
			}
		})
	}
}

// idlePhaseRows gives record's selectors every field of the phases rows the idle view carries.
func idlePhaseRows(view pods.IdleView) []record.PhaseRow {
	rows := make([]record.PhaseRow, len(view.Phases))
	for i, row := range view.Phases {
		rows[i] = record.PhaseRow{Issue: view.Issue, Role: row.Role, Claim: row.Claim,
			StepTask: row.StepTask, StepPlace: row.StepPlace, Entry: row.Entry}
	}
	return rows
}
