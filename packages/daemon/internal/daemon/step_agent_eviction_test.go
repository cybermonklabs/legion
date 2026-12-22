package daemon

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// stepAgentIn is what a fact's transaction over st reads of token's step agent (stepAgent), with
// sup the supervisor the daemon's outbox reaches.
func stepAgentIn(t *testing.T, st *store.Store, sup *supervisor, token claim.Token) workflow.StepAgent {
	t.Helper()
	w := &workflowRuntime{log: quietLogger()}
	w.outboxWake.Store(&outbox{supervisor: sup, project: "legion"})
	agent, err := store.ReadOnly(context.Background(), st.Pool(), "read a step's agent", func(ctx context.Context, tx pgx.Tx) (workflow.StepAgent, error) {
		return w.stepAgent(ctx, tx, token), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return agent
}

// overStepAgent runs a tester's claim the way an operator's stop leaves a step's agent once its
// issue left the workflow for good: the claim works at generation 3 in session ses-fixed, which it
// holds, and its model answers; LEGION-209 is done; and the operator stops the tester, which leaves
// the claim queued with its session kept, without ending its step's run. The stop's write is the
// one that marks the claim over (claims.over), and the machine takes the mark from that write. It
// returns what the engine reads of that run's agent where it writes the step's end, with the over
// claim's machine kept in memory where keep holds and evicted otherwise, and the store the claim
// is on.
func overStepAgent(t *testing.T, keep bool) (workflow.StepAgent, *store.Store, claim.Token) {
	t.Helper()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	st := openClaimsStore(t, pool)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	onTheClaimsStore(sup, st, keep)
	putOutboxIssue(t, pool, record.NewStore(), runningRoot("LEGION-209", phase.Implementing))
	token := mustClaimToken(t, "LEGION-209", claim.RoleTester)
	life, err := st.OpenTreeLifecycle(ctx, "legion", "LEGION-209", treelifecycle.AuthorityWorkflow)
	if err != nil {
		t.Fatal(err)
	}
	machine, release, created, err := sup.Create(ctx, supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-209",
		Issue: "LEGION-209", Role: claim.RoleTester, TreeEpoch: life.Epoch, State: supervise.StateWorking, Session: "ses-fixed",
		SessionFile: "/sessions/fixed.jsonl", Generation: 3}, "")
	if err != nil || !created {
		t.Fatalf("keep=%t: create the tester's claim: created=%t err=%v", keep, created, err)
	}
	admitted(t, machine)
	if err := machine.Handle(ctx, supervise.StreamAnswered{Claim: token, Model: "second/tester-model", Generation: 3}); err != nil {
		t.Fatalf("keep=%t: the tester's answer: %v", keep, err)
	}
	if _, err := pool.Exec(ctx, `update issues set status = 'done' where key = 'LEGION-209'`); err != nil {
		t.Fatalf("keep=%t: close LEGION-209: %v", keep, err)
	}
	if err := machine.Handle(ctx, supervise.RequestStop{Claim: token, By: supervise.AskedByOperator, Asked: true}); err != nil {
		t.Fatalf("keep=%t: stop the tester: %v", keep, err)
	}
	if held := machine.Claim(); !supervise.ClaimOver(&held) {
		t.Fatalf("keep=%t: the stopped tester is %s, over %t, want it queued and over: its stop's write left the mark", keep, held.State, held.Over)
	}
	release()
	if !keep {
		testwait.Eventually(t, "the over tester's machine to leave the supervisor", func() bool { return sup.count() == 0 })
	}
	requireOverMachines(t, sup, keep)
	return stepAgentIn(t, st, sup, token), st, token
}

// The record of a step names the session and the model of its agent where the engine writes the
// step's end (Engine.endRun, Config.StepAgent), and a run can end after its claim is over: an
// operator's stop of a worker whose issue is done leaves the claim queued and over without ending
// its step's run. The end names the same session and the same model whether the daemon still
// holds the over claim's machine or has evicted it, and a machine the daemon builds again from that
// stored claim, as a later lookup of it does, names them too.
func TestAnOverClaimsStepAgentMatchesBeforeAndAfterEviction(t *testing.T) {
	t.Parallel()
	want := workflow.StepAgent{Session: "ses-fixed", Model: "second/tester-model"}
	held, _, _ := overStepAgent(t, true)
	evicted, st, token := overStepAgent(t, false)
	if held != want || evicted != want {
		t.Fatalf("the over tester's step agent: held %+v, evicted %+v; want %+v both", held, evicted, want)
	}
	// The evicted claim's machine built again from its row, and kept.
	rebuilt, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	onTheClaimsStore(rebuilt, st, true)
	loadOverMachine(t, rebuilt, token)
	requireOverMachines(t, rebuilt, true)
	if got := stepAgentIn(t, st, rebuilt, token); got != want {
		t.Fatalf("the over tester's step agent read off a machine built from its row = %+v, want %+v", got, want)
	}
}

// errEndTheFact ends the test's fact transaction with a rollback, so the claims table the test
// hides comes back.
var errEndTheFact = errors.New("end the fact")

// A step's end is written in the fact's transaction after the read of its agent, so a read of an
// evicted over claim that fails names no agent and leaves that transaction usable: the read runs
// under a savepoint (storedClaimIn), which a failed read rolls back. The claims table is hidden
// inside the transaction, so the read fails there; the statement after it must still run. The
// same read with the table in place names the claim's session and kept model, which is the control.
func TestAFailedReadOfAnEvictedClaimsStepAgentLeavesTheFactUsable(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	st := openClaimsStore(t, pool)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	onTheClaimsStore(sup, st, false)
	putOutboxIssue(t, pool, record.NewStore(), runningRoot("LEGION-209", phase.Implementing))
	token := mustClaimToken(t, "LEGION-209", claim.RoleTester)
	c := putOverClaim(t, st, pool, supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-209", Issue: "LEGION-209",
		Role: claim.RoleTester, Session: "ses-fixed", SessionFile: "/sessions/fixed.jsonl", Generation: 3,
		AnsweredModel: "second/tester-model"})
	if holders, err := st.HoldSessions(ctx, "legion", token, supervise.RecordedHolds(c.Session, c.SessionFile)); err != nil {
		t.Fatalf("hold the session names: holders %v, %v", holders, err)
	}
	requireOverMachines(t, sup, false)
	if got, want := stepAgentIn(t, st, sup, token), (workflow.StepAgent{Session: "ses-fixed", Model: "second/tester-model"}); got != want {
		t.Fatalf("the evicted claim's step agent with its row readable = %+v, want %+v", got, want)
	}
	w := &workflowRuntime{log: quietLogger()}
	w.outboxWake.Store(&outbox{supervisor: sup, project: "legion"})
	var agent workflow.StepAgent
	var after error
	err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `alter table claims rename to claims_hidden_by_the_test`); err != nil {
			return fmt.Errorf("hide the claims table: %w", err)
		}
		agent = w.stepAgent(ctx, tx, token)
		_, after = tx.Exec(ctx, `select 1`)
		return errEndTheFact
	})
	if !errors.Is(err, errEndTheFact) {
		t.Fatalf("the fact's transaction: %v", err)
	}
	if agent != (workflow.StepAgent{}) {
		t.Errorf("the step agent of a failed read = %+v, want none", agent)
	}
	if after != nil {
		t.Errorf("the fact's statement after the failed read: %v, want it to run", after)
	}
}
