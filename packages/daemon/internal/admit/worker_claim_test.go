package admit

import (
	"context"
	"io"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// agentToken is the claim token of the agent named name on issue, in the test project.
func agentToken(t *testing.T, issue string, name claim.Agent) claim.Token {
	t.Helper()
	project, err := claim.ProjectToken(testProject)
	if err != nil {
		t.Fatal(err)
	}
	token, err := claim.AgentToken(project, issue, name)
	if err != nil {
		t.Fatal(err)
	}
	return token
}

// seedStoredClaim records token, a claim of issue in tree whose stored role is role, in state,
// suspended by suspendedBy ("" for none).
func seedStoredClaim(t *testing.T, pool *pgxpool.Pool, tree, issue string, token claim.Token, role claim.Role, state, suspendedBy string) {
	t.Helper()
	project, err := claim.ProjectToken(testProject)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(context.Background(), `insert into claims (token, project, tree, issue, role, generation, session, session_file,
		state, launch_failures, prompt_failures, prompt_retires, uncertain_streak, suspended_by)
		values ($1, $2, $3, $4, $5, 1, 'ses', '/sessions/ses.jsonl', $6, 0, 0, 0, 0, $7)`,
		string(token), project, tree, issue, string(role), state, suspendedBy); err != nil {
		t.Fatalf("seed the claim %s: %v", token, err)
	}
}

// startRoleStep starts the run of key's running step that role works, as the issue stands in the
// store, under token, raising entry, as the daemon's start writes it (workflow's startStep: the
// open run of its own place, which the seed opened under the role's own claim, ended first, as the
// start's settle ends it): so the record names token the claim of that step's open run.
func startRoleStep(t *testing.T, pool *pgxpool.Pool, key string, role claim.Role, token claim.Token, entry int64) {
	t.Helper()
	inTx(t, pool, func(tx pgx.Tx) {
		ctx := context.Background()
		records := record.NewStore()
		issue, err := records.Issue(ctx, tx, key)
		if err != nil || issue == nil {
			t.Fatalf("read %s: %v (recorded %t)", key, err, issue != nil)
		}
		at := fixedNow
		for _, step := range issue.Running {
			if step.Role != role {
				continue
			}
			place := step.Place.StepPlace(step.Task)
			open, err := records.OpenRuns(ctx, tx, []string{key})
			if err != nil {
				t.Fatalf("read the open runs of %s: %v", key, err)
			}
			for _, run := range open {
				if run.Ref.Place() == place {
					if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
						t.Fatalf("end the open run of %s at %+v: %v", key, place, err)
					}
				}
			}
			startStepRun(t, tx, records, key, issue.Generation, step.Task, step.Place, token, record.RunEntry{Entry: entry}, at)
			return
		}
		t.Fatalf("%s runs no step of the %s: %+v", key, role, issue.Running)
	})
}

// startStepRun starts the run of task of key at generation, at place, in tx, under token, raising
// entry, at at, with the step record its start keeps (record.Store.StartRun, record.StepRecord),
// as the daemon's start writes it: the record names token as the step's agent.
func startStepRun(t *testing.T, tx pgx.Tx, records record.Store, key string, generation uint64, task string, place record.TaskPlace,
	token claim.Token, entry record.RunEntry, at time.Time,
) {
	t.Helper()
	if _, err := records.StartRun(context.Background(), tx, storedTaskID(t, tx, records, key, generation, task), place, record.RunStart{Claim: token,
		StartedAt: at, Entry: entry,
		Record: func(record.StepRef) record.StepRecord {
			return record.StepRecord{Task: task, Step: place.Position, Kind: place.Kind, Agent: string(token), Generation: generation, StartedAt: &at}
		}}); err != nil {
		t.Fatalf("start the run of task %s of %s at %+v under %s: %v", task, key, place, token, err)
	}
}

// A slot holder testing on `implementer:a tester:a reviewer` is read as the claim of its step's
// agent, `…-implementer`, which the open run of the tester's step names: the repair over phase
// workers weighs the run of the agent that works the step, not the run of the role's own token,
// which holds no claim.
func TestASlotHolderIsReadAsTheClaimOfItsStepsAgent(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	const key = "LEGION-310"
	seedSlottedInPhase(t, pool, testProject, key, "A", phase.Testing, nil)
	keyed := agentToken(t, key, "implementer")
	inTx(t, pool, func(tx pgx.Tx) {
		if err := record.NewStore().PutPhase(context.Background(), tx,
			record.PhaseRow{Issue: key, Role: claim.RoleTester, Claim: keyed, StepTask: "a", StepPlace: 2}); err != nil {
			t.Fatalf("seed the tester's row: %v", err)
		}
	})
	startRoleStep(t, pool, key, claim.RoleTester, keyed, 2)
	seedStoredClaim(t, pool, key, key, keyed, claim.RoleTester, "ready", "")
	admission := newAdmission(t, 1, nil)

	inTx(t, pool, func(tx pgx.Tx) {
		ctx := context.Background()
		issues, slots, facts, err := admission.reread(ctx, tx)
		if err != nil {
			t.Fatalf("read the line: %v", err)
		}
		read, err := admission.readSlotHolders(ctx, tx, issues, slots, facts, "")
		if err != nil {
			t.Fatalf("read the slot holders: %v", err)
		}
		var tester []claim.Token
		for _, held := range read.holders {
			if held.issue.Key == key && held.role == claim.RoleTester {
				tester = append(tester, held.token)
			}
		}
		if len(tester) != 1 || tester[0] != keyed || read.runs[keyed].Claim == nil {
			t.Fatalf("the tester held of %s = %v, want the claim %s with its run", key, tester, keyed)
		}
	})
}

// A start the tester of `implementer:a tester:a reviewer` owes, held for its slot, would reach key
// a's claim `…-implementer`, which the open run of the tester's step names. That claim was stopped
// after the run started, so the row would only start a stopped worker, and the repair finishes it.
// A repair that weighed the claim of the role's own token, `…-tester`, finds no claim and keeps
// the row.
func TestAHeldStartOfAKeyedAgentStoppedSinceIsFinished(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	const key = "LEGION-310"
	seedSlottedInPhase(t, pool, testProject, key, "A", phase.Testing, nil)
	keyed := agentToken(t, key, "implementer")
	inTx(t, pool, func(tx pgx.Tx) {
		if err := record.NewStore().PutPhase(context.Background(), tx,
			record.PhaseRow{Issue: key, Role: claim.RoleTester, Claim: keyed, StepTask: "a", StepPlace: 2}); err != nil {
			t.Fatalf("seed the tester's row: %v", err)
		}
		if err := workflow.StartOrOwe(context.Background(), tx, record.NewStore(), key, record.SuperviseRequest{Op: "start", Tree: key,
			Role: claim.RoleTester, Generation: 1, Phase: phase.Testing, Task: "Test the widget.", NeedsSlot: true}, fixedNow); err != nil {
			t.Fatalf("queue the tester's held start: %v", err)
		}
	})
	startRoleStep(t, pool, key, claim.RoleTester, keyed, 2)
	seedStoredClaim(t, pool, key, key, keyed, claim.RoleTester, "retired", "")
	if _, err := pool.Exec(context.Background(), `update claims set retired_at_write_mark = (select max(write_mark) + 1 from outbox) where token = $1`,
		string(keyed)); err != nil {
		t.Fatalf("mark the stop after the held start: %v", err)
	}
	admission := newAdmission(t, 1, nil)
	var held int
	if err := pool.QueryRow(context.Background(), `select count(*) from outbox where kind = 'supervise' and issue = $1`, key).Scan(&held); err != nil || held != 1 {
		t.Fatalf("the held starts of %s = %d, %v; want the tester's one: the case's premise", key, held, err)
	}

	// The Dispatch fact is applied through the mirror, as the daemon applies it, whose write of the
	// issue's row is the record the pass runs for (Admission.Apply's pass rule).
	applyMirrored(t, pool, admission, "observe", intake.DispatchIssue{Key: "LEGION-9", Seq: 5, Type: "issue.updated", Status: "backlog",
		Title: "someone else's", Rank: "Z", ResolvedRepo: "acme/widgets"}, workflow.New(record.NewStore(), workflow.Config{Project: testProject,
		Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour, Clock: func() time.Time { return fixedNow }}, nil, workflowtest.Core))

	var after int
	if err := pool.QueryRow(context.Background(), `select count(*) from outbox where kind = 'supervise' and issue = $1 and payload->>'role' = 'tester'`, key).Scan(&after); err != nil {
		t.Fatalf("read the held starts of %s: %v", key, err)
	}
	if after != 0 {
		t.Fatalf("the held start of the tester's step stands, want it finished: key a's agent %s was stopped after it", keyed)
	}
}

// On a plan of two tasks whose implementer steps run under two agents that differ (impl-a and
// impl-b), while the implementer's phases row now names a's impl-a, phaseWorkersOf returns each
// open step's stored run, claim and entry (record.RunOfStep), and never
// deduplicates by role alone or reads the role's phases row:
//   - when both tasks run, both impl-a and impl-b are selected;
//   - when only task b runs, impl-b alone is selected and a's impl-a is not.
//
// The fault it catches is selecting one worker per role instead of per step. The control is
// phaseWorkersOf replacing record.RunOfStep(runs, issue.Key, step) with
// the role's first open run among runs: token deduplication leaves impl-a alone in
// subtest 1, and subtest 2 selects impl-a instead of impl-b.
func TestPhaseWorkersOfReadsEachTasksStepsAgent(t *testing.T) {
	t.Parallel()
	const key = "LEGION-311"
	implA := agentToken(t, key, "impl-a")
	implB := agentToken(t, key, "impl-b")
	stepA := record.RunningStep{Task: "a", Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1},
		Role: claim.RoleImplementer, Phase: phase.Implementing, Agent: "impl-a", RunsAsAgent: "impl-a"}
	stepB := record.RunningStep{Task: "b", Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1},
		Role: claim.RoleImplementer, Phase: phase.Implementing, Agent: "impl-b", RunsAsAgent: "impl-b"}
	pool := migratedPool(t)
	var runs []record.Run
	stored := &record.StoredPlan{
		Version: record.PlanVersion{Issue: key, Generation: 1, Version: 1},
		Tasks: []record.PlanTask{
			{Issue: key, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Do a.", State: record.TaskRunning, Place: stepA.Place},
			{Issue: key, Generation: 1, Task: "b", PlanVersion: 1, BlockText: "Do b.", State: record.TaskRunning, Place: stepB.Place},
		},
		Steps: map[string][]record.PlanStep{
			"a": {{Issue: key, Generation: 1, Task: "a", Position: 1, Role: "implementer", Type: "implementation", Agent: "impl-a"}},
			"b": {{Issue: key, Generation: 1, Task: "b", Position: 1, Role: "implementer", Type: "implementation", Agent: "impl-b"}},
		},
	}
	inTx(t, pool, func(tx pgx.Tx) {
		ctx, records := t.Context(), record.NewStore()
		issue := record.Issue{Key: key, Tree: key, Project: testProject, Repo: "acme/widgets",
			DefaultBranch: "main", GitHubRepo: "acme/widgets", Phase: phase.Implementing, Generation: 1, Status: "in_progress"}
		if err := recordtest.WriteIssue(ctx, tx, records, issue); err != nil {
			t.Fatal(err)
		}
		stored.Version.ArtifactID, stored.Version.Source = "plan", record.PlanSourceOwner
		stored.Version.GivenBy, stored.Version.GivenAt = agentToken(t, key, "architect"), fixedNow
		steps := append(slices.Clone(stored.Steps["a"]), stored.Steps["b"]...)
		if err := recordtest.PutPlan(ctx, tx, records, stored.Version, stored.Tasks, steps); err != nil {
			t.Fatal(err)
		}
		startStepRun(t, tx, records, key, 1, "a", stepA.Place, implA, record.RunEntry{Entry: 2}, fixedNow)
		startStepRun(t, tx, records, key, 1, "b", stepB.Place, implB, record.RunEntry{Entry: 1}, fixedNow)
		var err error
		runs, err = records.OpenRuns(ctx, tx, []string{key})
		if err != nil {
			t.Fatal(err)
		}
	})
	admission := &Admission{project: testProject, log: slog.New(slog.NewTextHandler(io.Discard, nil))}

	for _, tc := range []struct {
		name    string
		running []record.RunningStep
		want    []claim.Token
	}{
		{
			name:    "both tasks run at implementer under different agents",
			running: []record.RunningStep{stepA, stepB},
			want:    []claim.Token{implA, implB},
		},
		{
			name:    "only task b runs while the role's row names task a's agent",
			running: []record.RunningStep{stepB},
			want:    []claim.Token{implB},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			issue := record.Issue{Key: key, Tree: key, Project: testProject, Phase: phase.Implementing, Generation: 1,
				Status: "in_progress", Running: tc.running}
			project, err := claim.ProjectToken(testProject)
			if err != nil {
				t.Fatal(err)
			}
			workers := admission.phaseWorkersOf(project, issue, issue, runs)
			var got []claim.Token
			for _, worker := range workers {
				got = append(got, worker.token)
				wantTask, wantEntry := "a", int64(2)
				if worker.token == implB {
					wantTask, wantEntry = "b", 1
				}
				if worker.run.Ref.Task().String() != wantTask || worker.step.Task != wantTask ||
					worker.step.Place != stepA.Place || worker.run.Claim != worker.token ||
					worker.run.Entry.Entry != wantEntry || worker.issue.Phase != issue.Phase {
					t.Fatalf("phaseWorkersOf worker %s has step %+v and run %+v, want task %s's own entry %d",
						worker.token, worker.step, worker.run, wantTask, wantEntry)
				}
			}
			if !slices.Equal(got, tc.want) {
				t.Fatalf("phaseWorkersOf tokens = %v, want %v", got, tc.want)
			}
		})
	}
}

// On a plan of two tasks whose implementer steps run under two agents that differ (impl-a and
// impl-b), while the implementer's phases row now names a's impl-a, finishFencedStarts judges a
// held start of task b against b's agent impl-b and never against the role's phases row:
//   - when impl-b was retired after the start while impl-a is ready, the start is finished;
//   - when impl-a was retired after the start while impl-b is ready, the start stays owed.
//
// The assertion reads the held start's own row, by its id. A count of the issue's implementer
// starts would also count any entry repair starts the same pass queues.
//
// The fault it catches is judging task b's start against task a's claim. The control is
// record.owedStartsSQL selecting Claim from the issue's highest-entry stored run of the payload's
// role instead of record's queuedStartClaimSQL("outbox"), with no task or payload-claim filter.
// finishFencedStarts then reads impl-a's stop instead of the queued impl-b's:
// subtest 1 keeps the dead start and subtest 2 finishes the live one.
func TestFinishFencedStartsReadsEachTasksStepsAgent(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		aState   string
		bState   string
		wantHeld bool
	}{
		{
			name:     "task b's agent retired after the start while task a's is ready",
			aState:   "ready",
			bState:   "retired",
			wantHeld: false,
		},
		{
			name:     "task a's agent retired after the start while task b's is ready",
			aState:   "retired",
			bState:   "ready",
			wantHeld: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			const key = "LEGION-312"
			seedSlottedInPhase(t, pool, testProject, key, "A", phase.Implementing, nil)
			implA := agentToken(t, key, "impl-a")
			implB := agentToken(t, key, "impl-b")
			architect := agentToken(t, key, claim.Agent(claim.RoleArchitect))
			var heldID int64
			inTx(t, pool, func(tx pgx.Tx) {
				records := record.NewStore()
				v := record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "plan-artifact",
					Source: record.PlanSourceOwner, GivenBy: architect, GivenAt: fixedNow}
				tasks := []record.PlanTask{
					{Issue: key, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Do a.", State: record.TaskRunning,
						Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}},
					{Issue: key, Generation: 1, Task: "b", PlanVersion: 1, BlockText: "Do b.", State: record.TaskRunning,
						Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}},
				}
				steps := []record.PlanStep{
					{Issue: key, Generation: 1, Task: "a", Position: 1, Role: "implementer", Type: "implementation", Agent: "impl-a"},
					{Issue: key, Generation: 1, Task: "b", Position: 1, Role: "implementer", Type: "implementation", Agent: "impl-b"},
				}
				if err := records.DeletePlan(t.Context(), tx, key, 1); err != nil {
					t.Fatal(err)
				}
				if err := recordtest.PutPlan(context.Background(), tx, records, v, tasks, steps); err != nil {
					t.Fatalf("seed the two-task plan: %v", err)
				}
				if err := records.PutPhase(context.Background(), tx,
					record.PhaseRow{Issue: key, Role: claim.RoleImplementer, Claim: implB, StepTask: "b", StepPlace: 1, Entry: 1}); err != nil {
					t.Fatalf("seed b's implementer row: %v", err)
				}
				if err := records.PutPhase(context.Background(), tx,
					record.PhaseRow{Issue: key, Role: claim.RoleImplementer, Claim: implA, StepTask: "a", StepPlace: 1, Entry: 2}); err != nil {
					t.Fatalf("seed a's implementer row: %v", err)
				}
				startStepRun(t, tx, records, key, 1, "a", tasks[0].Place, implA, record.RunEntry{Entry: 2}, fixedNow)
				startStepRun(t, tx, records, key, 1, "b", tasks[1].Place, implB, record.RunEntry{Entry: 1}, fixedNow)
				if err := workflow.StartOrOwe(context.Background(), tx, records, key, record.SuperviseRequest{
					Op: "start", Tree: key, Role: claim.RoleImplementer, Claim: implB, PlanTask: "b",
					Generation: 1, Phase: phase.Implementing, Task: "Build b.", NeedsSlot: true,
				}, fixedNow); err != nil {
					t.Fatalf("queue task b's held start: %v", err)
				}
				if err := tx.QueryRow(context.Background(), `select id from outbox where kind = 'supervise' and issue = $1
					and payload->>'planTask' = 'b' and payload->>'task' = 'Build b.'`, key).Scan(&heldID); err != nil {
					t.Fatalf("read task b's held start: %v", err)
				}
			})
			seedStoredClaim(t, pool, key, key, implA, claim.RoleImplementer, tc.aState, "")
			seedStoredClaim(t, pool, key, key, implB, claim.RoleImplementer, tc.bState, "")
			// Keep the live claim caught up on its own entry so the entry repair does not
			// replace the start row this test is checking.
			markGivenEntry(t, pool, implA, 2)
			markGivenEntry(t, pool, implB, 1)
			for _, retired := range []struct {
				token claim.Token
				state string
			}{{implA, tc.aState}, {implB, tc.bState}} {
				if retired.state == "retired" {
					if _, err := pool.Exec(context.Background(),
						`update claims set retired_at_write_mark = (select max(write_mark) + 1 from outbox) where token = $1`,
						string(retired.token)); err != nil {
						t.Fatalf("mark %s retired after the held start: %v", retired.token, err)
					}
				}
			}
			admission := newAdmission(t, 1, nil)
			applyMirrored(t, pool, admission, "observe", intake.DispatchIssue{Key: "LEGION-9", Seq: 5, Type: "issue.updated", Status: "backlog",
				Title: "someone else's", Rank: "Z", ResolvedRepo: "acme/widgets"}, workflow.New(record.NewStore(), workflow.Config{Project: testProject,
				Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour, Clock: func() time.Time { return fixedNow }}, nil, workflowtest.Core))

			var held bool
			if err := pool.QueryRow(context.Background(), `select exists (select 1 from outbox where id = $1)`, heldID).Scan(&held); err != nil {
				t.Fatalf("read task b's held start of %s: %v", key, err)
			}
			if held != tc.wantHeld {
				t.Fatalf("task b's held start of %s stands %t after the pass, want %t", key, held, tc.wantHeld)
			}
		})
	}
}

// A held start of a plan of one task acts on the claim its stored run and queued start name,
// not on a different worker left on its role's report row. This is the same rule as a plan of
// several tasks: retiring the named worker finishes the start, while retiring the decoy does not.
func TestFinishFencedStartsWeighsAHeldStartOfAPlanOfOneTaskAgainstItsStoredClaim(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		namedState string
		rowState   string
		wantHeld   bool
	}{
		{
			name:       "the claim the start names was retired after it while the role's row names a ready one",
			namedState: "retired",
			rowState:   "ready",
			wantHeld:   false,
		},
		{
			name:       "the claim the role's row names was retired after the start while the claim the start names is ready",
			namedState: "ready",
			rowState:   "retired",
			wantHeld:   true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			const key = "LEGION-317"
			seedSlottedInPhase(t, pool, testProject, key, "A", phase.Implementing, nil)
			named := agentToken(t, key, "impl-named")
			row := agentToken(t, key, "impl-row")
			architect := agentToken(t, key, claim.Agent(claim.RoleArchitect))
			var heldID int64
			inTx(t, pool, func(tx pgx.Tx) {
				records := record.NewStore()
				v := record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "plan-artifact",
					Source: record.PlanSourceOwner, GivenBy: architect, GivenAt: fixedNow}
				tasks := []record.PlanTask{
					{Issue: key, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Do a.", State: record.TaskRunning,
						Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}},
				}
				steps := []record.PlanStep{
					{Issue: key, Generation: 1, Task: "a", Position: 1, Role: "implementer", Type: "implementation", Agent: "impl-row"},
				}
				if err := records.DeletePlan(t.Context(), tx, key, 1); err != nil {
					t.Fatal(err)
				}
				if err := recordtest.PutPlan(context.Background(), tx, records, v, tasks, steps); err != nil {
					t.Fatalf("seed the one-task plan: %v", err)
				}
				if err := records.PutPhase(context.Background(), tx,
					record.PhaseRow{Issue: key, Role: claim.RoleImplementer, Claim: row, StepTask: "a", StepPlace: 1, Entry: 1}); err != nil {
					t.Fatalf("seed a's implementer row: %v", err)
				}
				startStepRun(t, tx, records, key, 1, "a", tasks[0].Place, named, record.RunEntry{Entry: 1}, fixedNow)
				if err := workflow.StartOrOwe(context.Background(), tx, records, key, record.SuperviseRequest{
					Op: "start", Tree: key, Role: claim.RoleImplementer, Claim: named, PlanTask: "a",
					Generation: 1, Phase: phase.Implementing, Task: "Build a.", NeedsSlot: true,
				}, fixedNow); err != nil {
					t.Fatalf("queue task a's held start: %v", err)
				}
				if err := tx.QueryRow(context.Background(), `select id from outbox where kind = 'supervise' and issue = $1
					and payload->>'planTask' = 'a' and payload->>'task' = 'Build a.'`, key).Scan(&heldID); err != nil {
					t.Fatalf("read task a's held start: %v", err)
				}
			})
			seedStoredClaim(t, pool, key, key, named, claim.RoleImplementer, tc.namedState, "")
			seedStoredClaim(t, pool, key, key, row, claim.RoleImplementer, tc.rowState, "")
			markGivenEntry(t, pool, named, 1)
			for _, retired := range []struct {
				token claim.Token
				state string
			}{{named, tc.namedState}, {row, tc.rowState}} {
				if retired.state == "retired" {
					if _, err := pool.Exec(context.Background(),
						`update claims set retired_at_write_mark = (select max(write_mark) + 1 from outbox) where token = $1`,
						string(retired.token)); err != nil {
						t.Fatalf("mark %s retired after the held start: %v", retired.token, err)
					}
				}
			}
			a := newAdmission(t, 1, nil)
			if err := store.TransactScoped(context.Background(), testpg.ForProject(pool), "the test's fact", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
				ctx = a.OpenFact(ctx)
				issues, _, facts, err := a.reread(ctx, tx)
				if err != nil {
					return err
				}
				if _, err := a.finishFencedStarts(ctx, tx, issues, facts); err != nil {
					return err
				}
				return a.SettleFact(ctx, tx)
			}); err != nil {
				t.Fatalf("finish fenced starts: %v", err)
			}

			var held bool
			if err := pool.QueryRow(context.Background(), `select exists (select 1 from outbox where id = $1)`, heldID).Scan(&held); err != nil {
				t.Fatalf("read task a's held start of %s: %v", key, err)
			}
			if held != tc.wantHeld {
				t.Fatalf("task a's held start of %s stands %t after the pass, want %t", key, held, tc.wantHeld)
			}
		})
	}
}

// putTwoImplementerTasks writes key's plan at generation 1 of two tasks, a and b, each running at
// its step 1, an implementer's step of an agent of its own, impl-a's and impl-b's, and z, needing a
// and b and never started, the plan's one task that no task needs, as intake requires
// (record.HoldPlanSinks), as plan rows written through the store. It answers the two agents' claim
// tokens.
func putTwoImplementerTasks(t *testing.T, pool *pgxpool.Pool, key string) (claim.Token, claim.Token) {
	t.Helper()
	implA, implB := agentToken(t, key, "impl-a"), agentToken(t, key, "impl-b")
	inTx(t, pool, func(tx pgx.Tx) {
		v := record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "plan-artifact",
			Source: record.PlanSourceOwner, GivenBy: agentToken(t, key, claim.Agent(claim.RoleArchitect)), GivenAt: fixedNow}
		var tasks []record.PlanTask
		var steps []record.PlanStep
		for _, task := range []string{"a", "b"} {
			tasks = append(tasks, record.PlanTask{Issue: key, Generation: 1, Task: task, PlanVersion: 1, BlockText: "Do " + task + ".",
				State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}})
			steps = append(steps,
				record.PlanStep{Issue: key, Generation: 1, Task: task, Position: 1, Role: "implementer", Type: "implementation", Agent: claim.Agent("impl-" + task)},
				record.PlanStep{Issue: key, Generation: 1, Task: task, Position: 2, Role: "tester", Type: "testing", Agent: claim.Agent("test-" + task)})
		}
		tasks = append(tasks, record.PlanTask{Issue: key, Generation: 1, Task: "z", PlanVersion: 1, BlockText: "Do z.",
			State: record.TaskWaiting, Needs: []string{"a", "b"}})
		steps = append(steps, record.PlanStep{Issue: key, Generation: 1, Task: "z", Position: 1, Role: "reviewer", Type: "review", Agent: "review-z"})
		if err := record.NewStore().DeletePlan(t.Context(), tx, key, 1); err != nil {
			t.Fatal(err)
		}
		if err := recordtest.PutPlan(context.Background(), tx, record.NewStore(), v, tasks, steps); err != nil {
			t.Fatalf("seed the two-task plan of %s: %v", key, err)
		}
	})
	return implA, implB
}

// agentStart is the claim and the plan task a start row names, and the entry it carries.
type agentStart struct {
	claim    claim.Token
	planTask string
	entry    int64
}

// agentStartsOf is every start row of key's role that is no news-only start, oldest first, as the
// claim it names, its plan task and its entry.
func agentStartsOf(t *testing.T, pool *pgxpool.Pool, key string, role claim.Role) []agentStart {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select coalesce(payload->>'claim', ''), coalesce(payload->>'planTask', ''),
			coalesce((payload->>'entry')::bigint, 0)
		from outbox where kind = 'supervise' and issue = $1 and payload->>'op' = 'start' and payload->>'role' = $2
			and coalesce(payload->>'news', 'false') <> 'true' order by id`, key, string(role))
	if err != nil {
		t.Fatalf("read the starts of %s's %s: %v", key, role, err)
	}
	defer rows.Close()
	var got []agentStart
	for rows.Next() {
		var start agentStart
		if err := rows.Scan(&start.claim, &start.planTask, &start.entry); err != nil {
			t.Fatalf("read a start of %s's %s: %v", key, role, err)
		}
		got = append(got, start)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the starts of %s's %s: %v", key, role, err)
	}
	return got
}

// On a plan of two tasks whose implementer steps run under two agents that differ (impl-a and
// impl-b), each agent's claim ready, while the implementer's row now is a's (entry 4, b's entry 3),
// the slot repair weighs each agent against the entry of its own task's phases row and sends it
// that entry's work on its own task's scope (resumeSlottedWorkers, owedOf):
//   - impl-a given 3 and impl-b given 2, each behind its own entry: impl-a is sent a's entry 4 for
//     task a and impl-b b's entry 3 for task b, and no start of one agent carries the other task's
//     entry or names the other task;
//   - impl-b given 3, level with its own entry and behind the role's row now: impl-a alone is
//     sent its work, and impl-b nothing.
//
// The faults it catches are the repair starting a holder on the scope of the first open step of
// its role (its control: resumeSlottedWorkers starting the holder on workflow.Engine.PromotedScope
// of its role, under which both sends go out on task a's scope to impl-a and the one row left is
// impl-a's, failing the first case), and reading the role's row now instead of the holder's
// own step's row (under which b is sent a's entry 4 in both cases).
func TestTheSlotRepairSendsEachTasksAgentItsOwnEntryOnItsOwnTask(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		givenB int64
		wantB  bool
	}{
		{name: "each agent behind its own task's entry", givenB: 2, wantB: true},
		{name: "task b's agent level with its own entry and behind the role's row now", givenB: 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			const key = "LEGION-313"
			seedSlottedInPhase(t, pool, testProject, key, "A", phase.Implementing, nil)
			implA, implB := putTwoImplementerTasks(t, pool, key)
			inTx(t, pool, func(tx pgx.Tx) {
				records := record.NewStore()
				for _, row := range []record.PhaseRow{
					{Issue: key, Role: claim.RoleImplementer, Claim: implB, StepTask: "b", StepPlace: 1, Entry: 3, EntryTask: "Build b."},
					{Issue: key, Role: claim.RoleImplementer, Claim: implA, StepTask: "a", StepPlace: 1, Entry: 4, EntryTask: "Build a."},
				} {
					if err := records.PutPhase(context.Background(), tx, row); err != nil {
						t.Fatalf("seed task %s's implementer row: %v", row.StepTask, err)
					}
					startStepRun(t, tx, records, key, 1, row.StepTask, record.TaskPlace{Kind: record.PlaceStep, Position: row.StepPlace},
						row.Claim, record.RunEntry{Entry: row.Entry, Task: row.EntryTask}, fixedNow)
				}
			})
			seedStoredClaim(t, pool, key, key, implA, claim.RoleImplementer, "ready", "")
			seedStoredClaim(t, pool, key, key, implB, claim.RoleImplementer, "ready", "")
			markGivenEntry(t, pool, implA, 3)
			markGivenEntry(t, pool, implB, tc.givenB)
			if starts := agentStartsOf(t, pool, key, claim.RoleImplementer); len(starts) != 0 {
				t.Fatalf("the implementer starts of %s before the pass = %+v, want none: the case's premise", key, starts)
			}

			admission := newAdmission(t, 1, nil)
			applyMirrored(t, pool, admission, "observe", intake.DispatchIssue{Key: "LEGION-9", Seq: 5, Type: "issue.updated", Status: "backlog",
				Title: "someone else's", Rank: "Z", ResolvedRepo: "acme/widgets"}, workflow.New(record.NewStore(), workflow.Config{Project: testProject,
				Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour, Clock: func() time.Time { return fixedNow }}, nil, workflowtest.Core))

			want := []agentStart{{claim: implA, planTask: "a", entry: 4}}
			if tc.wantB {
				want = append(want, agentStart{claim: implB, planTask: "b", entry: 3})
			}
			if got := agentStartsOf(t, pool, key, claim.RoleImplementer); !slices.Equal(got, want) {
				t.Fatalf("the slot repair of %s started %+v, want %+v: each task's agent behind its own task's entry, sent it on its own task", key, got, want)
			}
		})
	}
}

// A promotion brings back the agent of each task's step of a member whose plan holds two tasks at
// steps of one role (startMidPhaseMembers): a member of the running tree in implementing
// with tasks a and b each at its implementer step, of impl-a and of impl-b, each claim suspended by
// the daemon, has impl-a started for task a and impl-b for task b, and no start of one agent names
// the other's task.
//
// The fault it catches is a promotion that brings back each role once, by the role's own token, on
// the scope of the first open step of the role (its control: startMidPhaseMembers reading the
// owner's scope from workflow.Engine.PromotedScope of its role, under which both starts go out on
// task a's scope to impl-a, and the one start row left is impl-a's for task a).
func TestAPromotionStartsTheAgentOfEachTasksStepOfOneRole(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories,
		Clock: func() time.Time { return fixedNow }}, log, workflowtest.Core)
	admission := New(record.NewStore(), engine, 1, testProject, log)
	admission.now = func() time.Time { return fixedNow }
	runningTree(t, pool, false)
	const member = "LEGION-307"
	parent := rmRoot
	putIssue(t, pool, record.Issue{Key: member, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject,
		Title: member, Tree: rmRoot, Parent: &parent, Phase: phase.Implementing, Generation: 1, Status: "in_progress",
		DispatchStatus: "in_progress", Rank: "B7", LastDispatchSeq: 1})
	// A ready role-level claim must not prevent either suspended task agent from starting.
	seedStoredClaim(t, pool, rmRoot, member, agentToken(t, member, claim.Agent(claim.RoleImplementer)), claim.RoleImplementer, "ready", "")
	implA, implB := putTwoImplementerTasks(t, pool, member)
	for _, token := range []claim.Token{implA, implB} {
		seedStoredClaim(t, pool, rmRoot, member, token, claim.RoleImplementer, "suspended", string(supervise.SuspendedByDaemon))
	}
	root := issue(t, pool, rmRoot)
	if err := store.TransactScoped(context.Background(), testpg.ForProject(pool), "the test's fact", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		ctx = admission.OpenFact(ctx)
		issues, _, _, err := admission.reread(ctx, tx)
		if err != nil {
			return err
		}
		if err := admission.startMidPhaseMembers(ctx, tx, root, issues, nil, false, fixedNow); err != nil {
			return err
		}
		return admission.SettleFact(ctx, tx)
	}); err != nil {
		t.Fatalf("promote the members of %s: %v", rmRoot, err)
	}

	var got []agentStart
	for _, start := range agentStartsOf(t, pool, member, claim.RoleImplementer) {
		got = append(got, agentStart{claim: start.claim, planTask: start.planTask})
	}
	if want := []agentStart{{claim: implA, planTask: "a"}, {claim: implB, planTask: "b"}}; !slices.Equal(got, want) {
		t.Fatalf("the promotion of %s started %+v, want %+v: each task's agent on its own task", member, got, want)
	}
}

// A promotion starts the step whose plan names no agent on the role's own claim, and never on the
// claim the role's phases row names (startMidPhaseMembers, through workflow.OpenStepWorkers and
// its pre-run placeClaim selection): a member of the running tree in implementing with
// tasks a and b each at its implementer step, a's under impl-a and b's naming no agent, while the
// implementer's row names impl-a's claim, has two owners, impl-a for task a and the role's own
// claim for task b, each claim suspended by the daemon, so a start of each task goes out, a's then
// b's. Only the planTask of each start is held here; the claim a start names is the workflow's
// (StartPromotedWorker and the start's record.StepRunClaim rule).
//
// The fault it catches is the pre-run owner read from another task's report. The control is
// OpenStepWorkers selecting the nonempty Claim of the highest-entry row of step.Role from rows
// instead of calling placeClaim in its no-open-run branch, leaving token deduplication intact.
// Both owners then become impl-a, so no start of task b goes out.
func TestAPromotionStartsAStepItsPlanNamesNoAgentForOnTheRolesOwnClaim(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories,
		Clock: func() time.Time { return fixedNow }}, log, workflowtest.Core)
	admission := New(record.NewStore(), engine, 1, testProject, log)
	admission.now = func() time.Time { return fixedNow }
	runningTree(t, pool, false)
	const member = "LEGION-308"
	parent := rmRoot
	putIssue(t, pool, record.Issue{Key: member, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject,
		Title: member, Tree: rmRoot, Parent: &parent, Phase: phase.Implementing, Generation: 1, Status: "in_progress",
		DispatchStatus: "in_progress", Rank: "B8", LastDispatchSeq: 1})
	implA := agentToken(t, member, "impl-a")
	project, err := claim.ProjectToken(testProject)
	if err != nil {
		t.Fatal(err)
	}
	own, err := claim.NewToken(project, member, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	inTx(t, pool, func(tx pgx.Tx) {
		records := record.NewStore()
		v := record.PlanVersion{Issue: member, Generation: 1, Version: 1, ArtifactID: "plan-artifact",
			Source: record.PlanSourceOwner, GivenBy: agentToken(t, member, claim.Agent(claim.RoleArchitect)), GivenAt: fixedNow}
		var tasks []record.PlanTask
		var steps []record.PlanStep
		for _, task := range []string{"a", "b"} {
			tasks = append(tasks, record.PlanTask{Issue: member, Generation: 1, Task: task, PlanVersion: 1, BlockText: "Do " + task + ".",
				State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}})
		}
		// z, needing a and b and never started, is the plan's one task that no task needs, as
		// intake requires (record.HoldPlanSinks).
		tasks = append(tasks, record.PlanTask{Issue: member, Generation: 1, Task: "z", PlanVersion: 1, BlockText: "Do z.",
			State: record.TaskWaiting, Needs: []string{"a", "b"}})
		steps = append(steps,
			record.PlanStep{Issue: member, Generation: 1, Task: "a", Position: 1, Role: "implementer", Type: "implementation", Agent: "impl-a"},
			record.PlanStep{Issue: member, Generation: 1, Task: "b", Position: 1, Role: "implementer", Type: "implementation"},
			record.PlanStep{Issue: member, Generation: 1, Task: "z", Position: 1, Role: "reviewer", Type: "review", Agent: "review-z"})
		// The seed's own plan goes first, as putTwoImplementerTasks does, so z stays the one task
		// that no task needs.
		if err := records.DeletePlan(t.Context(), tx, member, 1); err != nil {
			t.Fatal(err)
		}
		if err := recordtest.PutPlan(context.Background(), tx, records, v, tasks, steps); err != nil {
			t.Fatalf("seed the plan of %s: %v", member, err)
		}
		if err := records.PutPhase(context.Background(), tx,
			record.PhaseRow{Issue: member, Role: claim.RoleImplementer, Claim: implA, StepTask: "a", StepPlace: 1, Entry: 1}); err != nil {
			t.Fatalf("seed the implementer's row of %s: %v", member, err)
		}
	})
	for _, token := range []claim.Token{implA, own} {
		seedStoredClaim(t, pool, rmRoot, member, token, claim.RoleImplementer, "suspended", string(supervise.SuspendedByDaemon))
	}
	root := issue(t, pool, rmRoot)
	if err := store.TransactScoped(context.Background(), testpg.ForProject(pool), "the test's fact", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		ctx = admission.OpenFact(ctx)
		issues, _, _, err := admission.reread(ctx, tx)
		if err != nil {
			return err
		}
		if err := admission.startMidPhaseMembers(ctx, tx, root, issues, nil, false, fixedNow); err != nil {
			return err
		}
		return admission.SettleFact(ctx, tx)
	}); err != nil {
		t.Fatalf("promote the members of %s: %v", rmRoot, err)
	}

	var got []string
	for _, start := range agentStartsOf(t, pool, member, claim.RoleImplementer) {
		got = append(got, start.planTask)
	}
	if want := []string{"a", "b"}; !slices.Equal(got, want) {
		t.Fatalf("the promotion of %s started the tasks %v, want %v: task b's step names no agent, so its owner is the role's own claim, which is not impl-a", member, got, want)
	}
}

func TestAdmissionFencesHeldStartsAgainstTheirOwnTaskPhase(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := migratedPool(t)
	const key = "LEGION-314"
	seedSlottedInPhase(t, pool, testProject, key, "A", phase.Implementing, nil)
	putTwoImplementerTasks(t, pool, key)
	records := record.NewStore()
	inTx(t, pool, func(tx pgx.Tx) {
		if err := records.MoveTask(ctx, tx, storedTaskID(t, tx, records, key, 1, "b"), record.TaskPlace{Kind: record.PlaceStep, Position: 2}, record.TaskRunning); err != nil {
			t.Fatalf("move b to testing: %v", err)
		}
		// b's step runs: its tester's run is open at testing on test-b, as b's start opens it
		// (record.Store.StartRun); the fence keeps a start only where its task's run stands.
		startStepRun(t, tx, records, key, 1, "b", record.TaskPlace{Kind: record.PlaceStep, Position: 2},
			agentToken(t, key, "test-b"), record.RunEntry{Entry: 3}, fixedNow)
		for _, task := range []string{"a", "b"} {
			if err := workflow.StartOrOwe(ctx, tx, records, key, record.SuperviseRequest{
				Op: "start", Tree: key, Role: claim.RoleTester, Claim: agentToken(t, key, claim.Agent("test-"+task)),
				Generation: 1, Phase: phase.Testing, PlanTask: task, Task: "Test " + task + ".", Entry: 3,
			}, fixedNow); err != nil {
				t.Fatalf("queue a held testing start for %s: %v", task, err)
			}
		}
	})
	if got := agentStartsOf(t, pool, key, claim.RoleTester); len(got) != 2 {
		t.Fatalf("seeded held starts = %+v, want two", got)
	}
	a := newAdmission(t, 1, nil)
	if err := store.TransactScoped(context.Background(), testpg.ForProject(pool), "the test's fact", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		ctx = a.OpenFact(ctx)
		issues, _, facts, err := a.reread(ctx, tx)
		if err != nil {
			return err
		}
		if _, err := a.finishFencedStarts(ctx, tx, issues, facts); err != nil {
			return err
		}
		return a.SettleFact(ctx, tx)
	}); err != nil {
		t.Fatalf("finish fenced starts: %v", err)
	}
	want := []agentStart{{claim: agentToken(t, key, "test-b"), planTask: "b", entry: 3}}
	if got := agentStartsOf(t, pool, key, claim.RoleTester); !slices.Equal(got, want) {
		t.Fatalf("testing starts after the repair = %+v, want only b's %+v: a is implementing, b is testing", got, want)
	}
}

// A task's start survives the repair of held starts (finishFencedStarts) while its sibling's start
// is held by the issue's wait on its open child: the issue's tasks a and b stand at their testing
// step, a's start of testing held by the wait, whose owner a is (record.ChildrenWait.Owner, read
// from the store), and b's testing start queued. The repair keeps b's start and the wait on a's.
func TestAdmissionKeepsATasksStartWhileItsSiblingWaitsForChildren(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := migratedPool(t)
	const key = "LEGION-315"
	seedSlottedInPhase(t, pool, testProject, key, "A", phase.Implementing, nil)
	putTwoImplementerTasks(t, pool, key)
	parent := issue(t, pool, key)
	records := record.NewStore()
	testB := agentToken(t, key, "test-b")
	var held record.ChildrenWait
	inTx(t, pool, func(tx pgx.Tx) {
		for _, task := range []string{"a", "b"} {
			if err := records.MoveTask(ctx, tx, storedTaskID(t, tx, records, key, 1, task), record.TaskPlace{Kind: record.PlaceStep, Position: 2}, record.TaskRunning); err != nil {
				t.Fatalf("move %s to testing: %v", task, err)
			}
		}
		// b's step runs: its tester's run is open at testing on test-b, as b's start opens it; a's
		// start is held by the wait, so a has no open run.
		startStepRun(t, tx, records, key, 1, "b", record.TaskPlace{Kind: record.PlaceStep, Position: 2},
			testB, record.RunEntry{Entry: 3}, fixedNow)
		held = record.ChildrenWait{Owner: storedTaskID(t, tx, records, key, 1, "a"), Start: phase.Testing, Task: "Test a.",
			Reason: "a child is open", Since: fixedNow, Children: []string{"LEGION-316"}}
		parent.SetChildrenWait(&held)
		if err := recordtest.WriteIssue(ctx, tx, records, parent); err != nil {
			t.Fatalf("hold a's start for children: %v", err)
		}
		if err := workflow.StartOrOwe(ctx, tx, records, key, record.SuperviseRequest{
			Op: "start", Tree: key, Role: claim.RoleTester, Claim: testB,
			Generation: 1, Phase: phase.Testing, PlanTask: "b", Task: "Test b.", Entry: 3,
		}, fixedNow); err != nil {
			t.Fatalf("queue b's testing start: %v", err)
		}
	})
	want := []agentStart{{claim: testB, planTask: "b", entry: 3}}
	if got := agentStartsOf(t, pool, key, claim.RoleTester); !slices.Equal(got, want) {
		t.Fatalf("tester starts before the repair = %+v, want only b's %+v", got, want)
	}
	a := newAdmission(t, 1, nil)
	if err := store.TransactScoped(context.Background(), testpg.ForProject(pool), "the test's fact", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		ctx = a.OpenFact(ctx)
		issues, _, facts, err := a.reread(ctx, tx)
		if err != nil {
			return err
		}
		if _, err := a.finishFencedStarts(ctx, tx, issues, facts); err != nil {
			return err
		}
		return a.SettleFact(ctx, tx)
	}); err != nil {
		t.Fatalf("finish fenced starts: %v", err)
	}
	if wait := issue(t, pool, key).ChildrenWait; wait == nil || wait.Owner != held.Owner || wait.Start != held.Start || wait.Task != held.Task ||
		wait.Reason != held.Reason || !slices.Equal(wait.Children, held.Children) {
		t.Fatalf("the wait after the repair = %+v, want a's held start %+v", wait, held)
	}
	if got := agentStartsOf(t, pool, key, claim.RoleTester); !slices.Equal(got, want) {
		t.Fatalf("tester starts after the repair = %+v, want b's %+v to survive while a waits", got, want)
	}
}
