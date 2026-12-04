package admit

import (
	"context"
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
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// keyedToken is the claim token of the agent named name on issue, in the test project.
func keyedToken(t *testing.T, issue string, name claim.Agent) claim.Token {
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

// A slot holder testing on `implementer:a tester:a reviewer` is read as the claim of its step's
// agent, `…-implementer`, which the tester's row names: the repair over phase workers weighs the
// run of the agent that works the step, not the run of the role's own token, which holds no claim.
func TestASlotHolderIsReadAsTheClaimOfItsStepsAgent(t *testing.T) {
	pool := migratedPool(t)
	const key = "LEGION-310"
	seedSlottedInPhase(t, pool, testProject, key, "A", phase.Testing, nil)
	keyed := keyedToken(t, key, "implementer")
	inTx(t, pool, func(tx pgx.Tx) {
		if err := record.NewStore().PutPhase(context.Background(), tx,
			record.PhaseRow{Issue: key, Role: claim.RoleTester, Claim: keyed, StepTask: "a", StepPlace: 2, Entry: 2}); err != nil {
			t.Fatalf("seed the tester's row: %v", err)
		}
	})
	seedStoredClaim(t, pool, key, key, keyed, claim.RoleTester, "ready", "")
	admission := newAdmission(t, 1, nil)

	inTx(t, pool, func(tx pgx.Tx) {
		ctx := context.Background()
		issues, slots, facts, err := admission.reread(ctx, tx)
		if err != nil {
			t.Fatalf("read the line: %v", err)
		}
		read, err := admission.readSlotHolders(ctx, tx, issues, slots, facts)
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
// a's claim `…-implementer`, which the tester's row names. That claim was stopped after the row was
// written, so the row would only start a stopped worker, and the repair finishes it. A repair that
// weighed the claim of the role's own token, `…-tester`, finds no claim and keeps the row.
func TestAHeldStartOfAKeyedAgentStoppedSinceIsFinished(t *testing.T) {
	pool := migratedPool(t)
	const key = "LEGION-310"
	seedSlottedInPhase(t, pool, testProject, key, "A", phase.Testing, nil)
	keyed := keyedToken(t, key, "implementer")
	inTx(t, pool, func(tx pgx.Tx) {
		if err := record.NewStore().PutPhase(context.Background(), tx,
			record.PhaseRow{Issue: key, Role: claim.RoleTester, Claim: keyed, StepTask: "a", StepPlace: 2, Entry: 2}); err != nil {
			t.Fatalf("seed the tester's row: %v", err)
		}
		if err := workflow.StartOrOwe(context.Background(), tx, record.NewStore(), key, record.SuperviseRequest{Op: "start", Tree: key,
			Role: claim.RoleTester, Generation: 1, Phase: phase.Testing, Task: "Test the widget.", NeedsSlot: true}, fixedNow); err != nil {
			t.Fatalf("queue the tester's held start: %v", err)
		}
	})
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
		Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour, Clock: func() time.Time { return fixedNow }}, nil))

	var after int
	if err := pool.QueryRow(context.Background(), `select count(*) from outbox where kind = 'supervise' and issue = $1 and payload->>'role' = 'tester'`, key).Scan(&after); err != nil {
		t.Fatalf("read the held starts of %s: %v", key, err)
	}
	if after != 0 {
		t.Fatalf("the held start of the tester's step stands, want it finished: key a's agent %s was stopped after it", keyed)
	}
}

// On a plan of two tasks whose implementer steps run under two agents that differ (impl-a and
// impl-b), while the implementer's phases row now names a's impl-a, phaseWorkersOf returns the
// claim of each open step's own agent (record.StepAgentClaim) and never deduplicates by role alone
// or reads the role's phases row:
//   - when both tasks run, both impl-a and impl-b are selected;
//   - when only task b runs, impl-b alone is selected and a's impl-a is not.
//
// The fault it catches is phaseWorkersOf reading OpenRoleSteps or record.WorkerClaimOf alone (its
// control: removing the StepAgentClaim branch in phaseWorkersOf so it reads record.WorkerClaimOf
// over entries, under which subtest 1 returns impl-a alone and subtest 2 returns impl-a instead of
// impl-b).
func TestPhaseWorkersOfReadsEachTasksStepsAgent(t *testing.T) {
	t.Parallel()
	const key = "LEGION-311"
	project, err := claim.ProjectToken(testProject)
	if err != nil {
		t.Fatal(err)
	}
	implA := keyedToken(t, key, "impl-a")
	implB := keyedToken(t, key, "impl-b")
	stepA := record.RunningStep{Task: "a", Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1},
		Role: claim.RoleImplementer, Phase: phase.Implementing, Agent: "impl-a", ClaimsByTask: true}
	stepB := record.RunningStep{Task: "b", Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1},
		Role: claim.RoleImplementer, Phase: phase.Implementing, Agent: "impl-b", ClaimsByTask: true}
	entries := map[record.PhaseRole]record.PhaseEntry{
		{Issue: key, Role: claim.RoleImplementer}: {Entry: 2, Claim: implA, StepTask: "a"},
	}
	facts := record.LineFacts{}
	admission := &Admission{project: testProject}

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
			byKey := map[string]record.Issue{key: issue}
			workers := admission.phaseWorkersOf(project, issue, byKey, facts, entries)
			var got []claim.Token
			for _, worker := range workers {
				got = append(got, worker.token)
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
// The assertion reads the held start's own row, by its id: the same admission pass sends the live
// agent, which stands behind the entry its phases row names, that entry's work in a start row of its
// own (resumeSlottedWorkers), so a count of the issue's implementer starts also counts that row.
//
// The fault it catches is finishFencedStarts reading record.WorkerClaimOf over entries alone (its
// control: removing the owedStartClaim branch in finishFencedStarts, under which subtest 1 keeps
// the dead start and subtest 2 finishes the live start).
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
			implA := keyedToken(t, key, "impl-a")
			implB := keyedToken(t, key, "impl-b")
			architect := keyedToken(t, key, claim.Agent(claim.RoleArchitect))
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
				if err := records.PutPlan(context.Background(), tx, v, tasks, steps); err != nil {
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
				Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour, Clock: func() time.Time { return fixedNow }}, nil))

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
