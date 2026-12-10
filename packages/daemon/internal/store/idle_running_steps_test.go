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
		_, err := tx.Exec(ctx, `insert into task_fixes (issue, generation, task, fix, state, check_id, head, place, entry)
			values ('LEGION-209', 1, 'a', 7, 'running', 'k-ci', 'c0de', 1, 3)`)
		return err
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
		wantFix := 0
		if key == child.Key {
			wantFix = 7
		}
		keep, err := st.PodKeepOf(ctx, "legion", key)
		if err != nil || keep.RunningFix != wantFix || view.RunningFix != wantFix || recorded.RunningFix != wantFix ||
			view.FixRunning() != (wantFix > 0) || record.IssueStanding(key, keep).RunningFix != wantFix {
			t.Errorf("%s: kept pod fix %d, idle fix %d, issue fix %d, error %v; want actual fix %d in every read",
				key, keep.RunningFix, view.RunningFix, recorded.RunningFix, err, wantFix)
		}
		if key == child.Key && (len(viewed) != 1 || viewed[0].Role != claim.RoleImplementer) {
			t.Errorf("%s, a child of an issue at the checker's step: the idle view reads %+v, want its own step, the implementer's", key, viewed)
		}
	}
}

// The idle view carries each role's phases row as the record holds it (pods.IdleView.Phases), the
// claim it names and the task of the step it runs, and the project it was read under, so the worker
// of a role is read from it by record.WorkerClaim, the one rule: here the tester's row names key
// a's agent on step 2, which works the tester's step, and the implementer's names another agent
// with no step, so the implementer's worker is the role's own token.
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
	want := map[claim.Role]pods.IdlePhase{claim.RoleTester: {Claim: keyed, StepTask: "a"}, claim.RoleImplementer: {Claim: stepless}}
	if !view.Found || view.Project != "legion" || !maps.Equal(view.Phases, want) {
		t.Fatalf("the idle view of project %q carries the phases rows %v, want %v under legion", view.Project, view.Phases, want)
	}
	for role, worker := range map[claim.Role]claim.Token{claim.RoleTester: keyed, claim.RoleImplementer: "legion-legion-legion-208-implementer"} {
		row := view.Phases[role]
		got, err := record.WorkerClaim(view.Project, view.Issue, role, []record.PhaseRow{{Issue: view.Issue, Role: role, Claim: row.Claim, StepTask: row.StepTask}})
		if err != nil || got != worker {
			t.Errorf("the %s's worker read from the idle view = %q, %v; want %s", role, got, err, worker)
		}
	}
}
