package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// overTaskOutcome runs the sequence the review reproduced, on an over claim kept in memory or
// evicted: the implementer is started on implementing with its task held, the operator stops it
// (its session ends, the claim queued holding the task), the parent's move to awaiting_children
// queues its `retire_task` row, a person sets the parent to icebox before the row runs, so that the
// queued claim is over, the row runs, the parent comes back to implementing at the same run, and the
// operator retries the claim, which comes up. It returns the task the store holds after the row,
// and the prompts the worker was sent once it came up.
func overTaskOutcome(t *testing.T, keep bool) (*supervise.Delivery, []fake.Prompt) {
	t.Helper()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: "LEGION-208", Title: "Parent", Phase: phase.Implementing, Generation: 1, Status: "in_progress"}
	putOutboxIssue(t, pool, records, issue)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	sup.deps.StepStands = (&workflowRuntime{pool: pool, records: records}).stepStands
	st := openClaimsStore(t, pool)
	onTheClaimsStore(sup, st, keep)
	life, err := st.OpenTreeLifecycle(ctx, "legion", issue.Tree, treelifecycle.AuthorityWorkflow)
	if err != nil {
		t.Fatal(err)
	}
	token := mustClaimToken(t, issue.Key, claim.RoleImplementer)
	machine, release, _, err := sup.Create(ctx, supervise.Claim{Token: token, Project: "legion", Tree: issue.Tree, Issue: issue.Key,
		Role: claim.RoleImplementer, TreeEpoch: life.Epoch, State: supervise.StateQueued}, "")
	if err != nil {
		t.Fatalf("keep=%t: create the implementer claim: %v", keep, err)
	}
	runner := &outbox{pool: pool, records: records, supervisor: sup, tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(),
		log: quietLogger(), now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
		acts: outboxActs{
			provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
				return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/LEGION-208"}, nil
			},
		},
	}
	const stopped = "Continue Parent. Issue: LEGION-208. Phase: implementing. Reason: a review asked for changes."
	// The phase's start raised the implementer's entry 1 on its step's run, as the entry into a
	// phase does (workflow's enter), and names that entry: the outbox holds a start to its own run,
	// entry included (outboxStartStands). Its launch names its row as its source
	// (supervise.WorkflowLaunch), which row 0 is not.
	seedEntryRun(t, pool, issue.Key, claim.RoleImplementer, record.RunEntry{Entry: 1, Task: stopped, Given: stopped}, time.Time{})
	start := mustOutboxRow(t, issue.Key, record.SuperviseRequest{
		Op: "start", Tree: issue.Tree, Role: claim.RoleImplementer, Generation: 1, Phase: phase.Implementing, Entry: 1, Task: stopped,
	}, time.Now())
	start.ID = nextOutboxID(t, pool)
	if err := runner.execute(ctx, start); err != nil {
		t.Fatalf("keep=%t: start the implementer on its phase: %v", keep, err)
	}
	if err := machine.Handle(ctx, supervise.RequestStop{Claim: token, By: supervise.AskedByOperator, Asked: true}); err != nil {
		t.Fatalf("keep=%t: stop the implementer: %v", keep, err)
	}
	machine.Wait()
	if c := machine.Claim(); c.State != supervise.StateQueued || supervise.ClaimOver(&c) || c.Pending == nil || c.Pending.Task != stopped {
		t.Fatalf("keep=%t: after the stop the implementer is %s (over %t) holding %+v, want queued, not over while its issue is in the workflow, holding the phase's task",
			keep, c.State, c.Over, c.Pending)
	}

	waiting := issue
	waiting.Phase = phase.AwaitingChildren
	waiting.ChildrenWait = &record.ChildrenWait{Start: phase.Implementing, Task: stopped, Reason: "a child is open", Since: time.Now()}
	putOutboxIssue(t, pool, records, waiting)
	// The parent leaves the workflow for good before its row runs: the status write marks its queued
	// claim over (issues_status_moves_claims_over). A status written in SQL sends no reload word, so
	// the test hands the machine the one the reload sends each machine of the issue the supervisor
	// holds (supervisor.overMoved).
	if _, err := pool.Exec(ctx, `update issues set status = 'icebox' where key = $1`, issue.Key); err != nil {
		t.Fatalf("keep=%t: set %s to icebox: %v", keep, issue.Key, err)
	}
	if err := machine.Handle(ctx, supervise.OverMoved{Claim: token}); err != nil {
		t.Fatalf("keep=%t: tell the implementer its over mark moved: %v", keep, err)
	}
	if c := machine.Claim(); !supervise.ClaimOver(&c) {
		t.Fatalf("keep=%t: once %s is in icebox the implementer is %s, over %t; want it queued and over", keep, issue.Key, c.State, c.Over)
	}
	release()
	requireOverMachines(t, sup, keep)

	if err := runner.execute(ctx, mustOutboxRow(t, issue.Key, record.SuperviseRequest{
		Op: "retire_task", Tree: issue.Tree, Role: claim.RoleImplementer, Generation: 1, Phase: phase.Implementing, Entry: 1,
	}, time.Now())); err != nil {
		t.Fatalf("keep=%t: run the retirement: %v", keep, err)
	}
	held, found, err := st.ReadClaim(ctx, token)
	if err != nil || !found || !supervise.ClaimOver(&held) {
		t.Fatalf("keep=%t: read the implementer after the retirement: state %s, over %t (found %t, %v); want it queued and over",
			keep, held.State, held.Over, found, err)
	}

	// The parent's return writes its status back into the workflow, which clears the claim's over
	// mark, and the reload's word reaches a machine the supervisor still holds.
	putOutboxIssue(t, pool, records, issue)
	if kept, ok := sup.Machine(token); ok {
		if err := kept.Handle(ctx, supervise.OverMoved{Claim: token}); err != nil {
			t.Fatalf("keep=%t: tell the implementer its over mark moved back: %v", keep, err)
		}
	}
	retried, release, found, err := sup.MachineOf(ctx, token)
	if err != nil || !found {
		t.Fatalf("keep=%t: look the implementer up for the operator's retry: found %t, %v", keep, found, err)
	}
	defer release()
	if err := retried.Handle(ctx, supervise.RequestAskedRetry{Claim: token, By: supervise.AskedByOperator}); err != nil {
		t.Fatalf("keep=%t: the operator's retry: %v", keep, err)
	}
	conn := fake.NewConn()
	sup.deps.Conns.(*fake.Conns).Register(token, conn)
	generation := retried.Claim().Generation
	for _, ev := range []supervise.Event{
		supervise.StreamHello{Claim: token, Generation: generation},
		supervise.RequestRegister{Claim: token, Generation: generation, Session: "ses-impl", SessionFile: "/tmp/impl.jsonl"},
		supervise.RequestReady{Claim: token, Generation: generation, Session: "ses-impl"},
	} {
		if err := retried.Handle(ctx, ev); err != nil {
			t.Fatalf("keep=%t: handle %T: %v", keep, ev, err)
		}
	}
	retried.Wait()
	return held.Pending, conn.Prompts()
}

// A `retire_task` row retires the stopped phase's task of an over claim the supervisor no longer
// holds in memory as it does one it holds: the row rebuilds the evicted machine (MachineOf), so
// the store keeps no task of the stopped phase, and the worker the operator's retry brings back
// after the parent's return to that phase is sent nothing of it. The evicted arm is the sequence
// that sent "Continue Parent. Issue: LEGION-208. Phase: implementing." while the row looked the
// claim up in memory alone.
func TestARetireTaskRowMatchesBeforeAndAfterEviction(t *testing.T) {
	t.Parallel()
	for _, keep := range []bool{true, false} {
		pending, prompts := overTaskOutcome(t, keep)
		if pending != nil || len(prompts) != 0 {
			t.Errorf("keep=%t: after the retirement the store holds %+v and the worker was sent %+v; want no task and no prompt", keep, pending, prompts)
		}
	}
}

// overLookOutcome runs a reported `retire_look` row of look 1 on an over tester claim (queued, its
// lingering root done) that spent prompt budgets, kept in memory or evicted, and returns the claim
// the store holds after it.
func overLookOutcome(t *testing.T, keep bool) supervise.Claim {
	t.Helper()
	r := newLookRetirement(t)
	st := openClaimsStore(t, r.pool)
	onTheClaimsStore(r.sup, st, keep)
	life, err := st.OpenTreeLifecycle(r.ctx, "legion", r.root.Tree, treelifecycle.AuthorityWorkflow)
	if err != nil {
		t.Fatal(err)
	}
	putOverClaim(t, st, r.pool, supervise.Claim{Token: r.token, Project: "legion", Tree: r.root.Tree, Issue: r.root.Key,
		Role: claim.RoleTester, TreeEpoch: life.Epoch, Generation: 1, Session: "ses_tester",
		SessionFile: "/sessions/tester.jsonl", Budgets: supervise.Budgets{PromptFailures: 2, PromptRetires: 1}})
	loadOverMachine(t, r.sup, r.token)
	requireOverMachines(t, r.sup, keep)
	r.retire(true)
	held, found, err := st.ReadClaim(r.ctx, r.token)
	if err != nil || !found {
		t.Fatalf("keep=%t: read the tester after the row: found %t, %v", keep, found, err)
	}
	return held
}

// A reported `retire_look` row counts the look served by an over claim the supervisor no longer
// holds in memory, and starts its prompt budgets again, as it does for one it holds: the row
// rebuilds the evicted machine (MachineOf) rather than finishing without acting.
func TestARetireLookRowMatchesBeforeAndAfterEviction(t *testing.T) {
	t.Parallel()
	for _, keep := range []bool{true, false} {
		held := overLookOutcome(t, keep)
		if held.ServingCheckLook.Look != 1 || held.Budgets.PromptFailures != 0 || held.Budgets.PromptRetires != 0 {
			t.Errorf("keep=%t: after the reported row the store holds serving look %+v and budgets %+v; want look 1 served and no prompt failures or retirements",
				keep, held.ServingCheckLook, held.Budgets)
		}
	}
}
