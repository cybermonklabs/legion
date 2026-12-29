package daemon

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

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

func retiredStepAgent(t *testing.T, keep bool) (workflow.StepAgent, *store.Store, claim.Token) {
	t.Helper()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	st := openClaimsStore(t, pool)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	onTheClaimsStore(sup, st, keep)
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
	if err := machine.Handle(ctx, supervise.RequestStop{Claim: token, By: supervise.SuspendedByOperator}); err != nil {
		t.Fatalf("keep=%t: stop the tester: %v", keep, err)
	}
	release()
	requireRetiredMachines(t, sup, keep)
	return stepAgentIn(t, st, sup, token), st, token
}

func TestARetiredClaimsStepAgentMatchesBeforeAndAfterEviction(t *testing.T) {
	t.Parallel()
	want := workflow.StepAgent{Session: "ses-fixed", Model: "second/tester-model"}
	held, _, _ := retiredStepAgent(t, true)
	evicted, st, token := retiredStepAgent(t, false)
	if held != want || evicted != want {
		t.Fatalf("the retired tester's step agent: held %+v, evicted %+v; want %+v both", held, evicted, want)
	}
	rebuilt, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	onTheClaimsStore(rebuilt, st, true)
	loadRetiredMachine(t, rebuilt, token)
	requireRetiredMachines(t, rebuilt, true)
	if got := stepAgentIn(t, st, rebuilt, token); got != want {
		t.Fatalf("the retired tester's step agent read off a machine built from its row = %+v, want %+v", got, want)
	}
}

var errEndTheFact = errors.New("end the fact")

func TestAFailedReadOfAnEvictedClaimsStepAgentLeavesTheFactUsable(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	st := openClaimsStore(t, pool)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	onTheClaimsStore(sup, st, false)
	token := mustClaimToken(t, "LEGION-209", claim.RoleTester)
	c := supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-209", Issue: "LEGION-209", Role: claim.RoleTester,
		State: supervise.StateRetired, Session: "ses-fixed", SessionFile: "/sessions/fixed.jsonl", Generation: 3,
		AnsweredModel: "second/tester-model"}
	if err := st.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	if holders, err := st.HoldSessions(ctx, "legion", token, supervise.RecordedHolds(c.Session, c.SessionFile)); err != nil {
		t.Fatalf("hold the session names: holders %v, %v", holders, err)
	}
	requireRetiredMachines(t, sup, false)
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
