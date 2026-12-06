package admit

import (
	"context"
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

// seedTesterStep records the plan `implementer:a tester:a reviewer` of key at generation 1 with
// task a running at its tester's step, and the tester's row of that step naming token: the row
// the worker of the step is read from (record.StepRowOf, record.StepClaim).
func seedTesterStep(t *testing.T, pool *pgxpool.Pool, key string, token claim.Token) {
	t.Helper()
	version := record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "artifact-plan-310", Source: record.PlanSourceOwner,
		GivenBy: "legion-legion-legion-310-architect", GivenAt: fixedNow.Add(-time.Hour)}
	task := record.PlanTask{Issue: key, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Build the widget.", State: record.TaskRunning,
		Place: record.TaskPlace{Kind: record.PlaceStep, Position: 2}}
	steps := []record.PlanStep{
		{Issue: key, Generation: 1, Task: "a", Position: 1, Role: "implementer", Type: "implementation"},
		{Issue: key, Generation: 1, Task: "a", Position: 2, Role: "tester", Type: "testing"},
		{Issue: key, Generation: 1, Task: "a", Position: 3, Role: "reviewer", Type: "review"},
	}
	inTx(t, pool, func(tx pgx.Tx) {
		records := record.NewStore()
		if err := records.PutPlan(context.Background(), tx, version, []record.PlanTask{task}, steps); err != nil {
			t.Fatalf("seed the plan of %s: %v", key, err)
		}
		if err := records.PutPhase(context.Background(), tx,
			record.PhaseRow{Issue: key, Role: claim.RoleTester, Claim: token, StepTask: "a", StepPlace: 2, Entry: 2}); err != nil {
			t.Fatalf("seed the tester's row: %v", err)
		}
	})
}

// A slot holder testing on `implementer:a tester:a reviewer` is read as the claim of its step's
// agent, `…-implementer`, which the tester's step's own row names: the repair over phase workers
// weighs the run of the agent that works the step, not the run of the role's own token, which
// holds no claim.
func TestASlotHolderIsReadAsTheClaimOfItsStepsAgent(t *testing.T) {
	pool := migratedPool(t)
	const key = "LEGION-310"
	seedSlottedInPhase(t, pool, testProject, key, "A", phase.Testing, nil)
	keyed := keyedToken(t, key, "implementer")
	seedTesterStep(t, pool, key, keyed)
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

// A start the tester owes, held for its slot, that names key a's claim `…-implementer` reaches that
// claim (record.SuperviseRequest.ClaimOf, the claim the outbox starts). That claim was stopped
// after the start was written, so the start would only start a stopped worker, and the repair
// finishes it. A repair that weighed the claim of the role's own token, `…-tester`, finds no claim
// and keeps the row. The claim is read off the start itself (record.OwedStart.Claim), whatever
// claim a phases row of the role names.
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
			Role: claim.RoleTester, Claim: keyed, Generation: 1, Phase: phase.Testing, Task: "Test the widget.", NeedsSlot: true}, fixedNow); err != nil {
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
