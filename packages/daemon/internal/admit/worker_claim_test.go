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
		Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour, Clock: func() time.Time { return fixedNow }}, nil))

	var after int
	if err := pool.QueryRow(context.Background(), `select count(*) from outbox where kind = 'supervise' and issue = $1 and payload->>'role' = 'tester'`, key).Scan(&after); err != nil {
		t.Fatalf("read the held starts of %s: %v", key, err)
	}
	if after != 0 {
		t.Fatalf("the held start of the tester's step stands, want it finished: key a's agent %s was stopped after it", keyed)
	}
}
