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
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/supervise"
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

// Each idle claim carries its own stored run's task and role, not one worker selected for the
// whole role. A completed earlier step of the same keyed claim does not replace its open step.
func TestTheIdleViewCarriesTheClaimOfEachOpenRun(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := context.Background()
	records := record.NewStore()
	st.ReadIdleRecordsWith(func(ctx context.Context, tx pgx.Tx, issue string, generation uint64, standing pods.StepStanding, claims []pods.IdleClaim) error {
		return record.FillIdleClaims(ctx, records, tx, issue, generation, standing, claims)
	})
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
	for token, role := range map[claim.Token]claim.Role{keyed: claim.RoleTester, other: claim.RoleImplementer} {
		if err := st.PutClaim(ctx, supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-208", Issue: "LEGION-208",
			Role: role, Generation: 1, State: supervise.StateIdle}); err != nil {
			t.Fatal(err)
		}
	}
	view := idleViewOf(t, st, "LEGION-208")
	if !view.Found || view.Project != "legion" || len(view.Claims) != 2 {
		t.Fatalf("the idle view = %+v; want both stored claims under legion", view)
	}
	for _, c := range view.Claims {
		task, role, at := "b", claim.RoleImplementer, phase.Implementing
		if c.Token == keyed {
			task, role, at = "a", claim.RoleTester, phase.Testing
		}
		if c.WorkTask != task || c.WorkRole != role || c.WorkPhase != at {
			t.Errorf("claim %s works %s/%s/%s; want %s/%s/%s", c.Token, c.WorkTask, c.WorkRole, c.WorkPhase, task, role, at)
		}
	}
}

// A newer report of the same role cannot replace an open step's older entry or its worker.
// The sibling is another task's run, or an ended run of another place of the same task.
func TestTheIdleViewKeepsAnOlderStepsOwnRowBesideANewerSibling(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	const own, sibling = claim.Token("legion-legion-legion-208-implementer-2"), claim.Token("legion-legion-legion-208-implementer-3")
	for _, task := range []string{"a", "b"} {
		t.Run("the newer run belongs to task "+task, func(t *testing.T) {
			st := migratedStore(t)
			ctx, records := t.Context(), record.NewStore()
			st.ReadIdleRecordsWith(func(ctx context.Context, tx pgx.Tx, issue string, generation uint64, standing pods.StepStanding, claims []pods.IdleClaim) error {
				return record.FillIdleClaims(ctx, records, tx, issue, generation, standing, claims)
			})
			var older, newer record.Run
			if err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				at := time.Date(2026, 11, 18, 0, 0, 0, 0, time.UTC)
				version := record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "plan-artifact",
					Source: record.PlanSourceOwner, GivenBy: "legion-legion-legion-208-architect", GivenAt: at}
				tasks := []record.PlanTask{
					{Issue: key, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Build a.", State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceStep, Position: 2}},
					{Issue: key, Generation: 1, Task: "b", PlanVersion: 1, BlockText: "Build b.", State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}},
				}
				steps := []record.PlanStep{
					{Issue: key, Generation: 1, Task: "a", Position: 1, Role: "implementer", Type: "implementation", Agent: "impl-a"},
					{Issue: key, Generation: 1, Task: "a", Position: 2, Role: "implementer", Type: "implementation", Agent: "impl-a"},
					{Issue: key, Generation: 1, Task: "b", Position: 1, Role: "implementer", Type: "implementation", Agent: "impl-b"},
				}
				if err := records.PutPlan(ctx, tx, version, tasks, steps); err != nil {
					return err
				}
				start := func(id string, position int, token claim.Token, entry int64) (record.Run, error) {
					return records.StartRun(ctx, tx, storedTaskID(t, tx, records, key, 1, id), record.TaskPlace{Kind: record.PlaceStep, Position: position},
						record.RunStart{Claim: token, StartedAt: at.Add(time.Duration(entry) * time.Minute), Entry: record.RunEntry{Entry: entry},
							Record: func(record.StepRef) record.StepRecord {
								return record.StepRecord{Task: id, Step: position, Kind: record.PlaceStep, Role: "implementer", Agent: string(token), Generation: 1, StartedAt: &at}
							}})
				}
				var err error
				older, err = start("a", 2, own, 7)
				if err != nil {
					return err
				}
				newer, err = start(task, 1, sibling, 8)
				if err != nil {
					return err
				}
				if task == "a" {
					if _, _, err := records.EndRun(ctx, tx, newer.Ref, ""); err != nil {
						return err
					}
				}
				// The issue is recorded first: a phases row is of a recorded issue (phases_issue_fkey).
				if _, err := recordtest.SeedAt(ctx, tx, records, record.Issue{Key: key, Tree: key, Project: "LEGION", Title: "root",
					Generation: 1, Status: "in_progress", Rank: "A", LastDispatchSeq: 1,
					Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}, phase.Implementing); err != nil {
					return err
				}
				for _, run := range []record.Run{older, newer} {
					if err := records.PutPhase(ctx, tx, record.PhaseRow{Issue: key, Role: run.Role, Claim: run.Claim,
						StepTask: run.Ref.Task().String(), StepPlace: run.Ref.Position()}); err != nil {
						return err
					}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			for _, token := range []claim.Token{own, sibling} {
				if err := st.PutClaim(ctx, supervise.Claim{Token: token, Project: "legion", Tree: key, Issue: key,
					Role: claim.RoleImplementer, Generation: 1, State: supervise.StateIdle}); err != nil {
					t.Fatal(err)
				}
			}
			view := idleViewOf(t, st, key)
			if !view.Planned || len(view.Running) != 2 || view.Running[0].Task != "a" || view.Running[0].Position != 2 {
				t.Fatalf("the idle view's steps = %+v; want a at step 2 beside b", view.Running)
			}
			index := slices.IndexFunc(view.Claims, func(c pods.IdleClaim) bool { return c.Token == own })
			if index < 0 {
				t.Fatal("the idle view lost the older step's actual claim")
			}
			if c := view.Claims[index]; c.RowEntry != 7 || c.WorkTask != "a" || c.WorkRole != claim.RoleImplementer || c.WorkPhase != phase.Implementing {
				t.Fatalf("the older step's claim = %+v; want task a's own stored run at entry 7", c)
			}
			if err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				rows, err := records.Phases(ctx, tx, key)
				if err != nil {
					return err
				}
				entries, err := records.EntryRuns(ctx, tx, []string{key})
				if err != nil {
					return err
				}
				row := recordtest.RowNow(rows, entries, key, claim.RoleImplementer)
				entry, found := record.RoleEntryRun(entries, key, claim.RoleImplementer)
				if !found || entry.Ref != newer.Ref || entry.Claim != sibling || row.StepTask != task || row.StepPlace != 1 {
					t.Fatalf("the role's current report = %+v, run %+v; want the newer sibling while the older open claim keeps entry 7", row, entry)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}
