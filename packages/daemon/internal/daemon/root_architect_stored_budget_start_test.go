package daemon

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// No failure budget ends an architect now (supervise's exhausts: INFRA-3570's hourly hold holds its launch at the
// limit). A release before the hourly hold ended a tree root architect whose launch failures ran out, and stored its
// claim failed with no exhausted_at. The boot applies that stored claim's failed fact (workflowRuntime.applyTerminal),
// which queues the root architect's worker-died notice on its own issue and no message to a person. The workflow's
// start of the architect then launches the claim again, as a start launches every other failed claim (startRetry).
func TestAStartOfARootArchitectWhoseStoredClaimSpentAFailureBudgetLaunchesItAgainAndMessagesNoPerson(t *testing.T) {
	t.Parallel()
	root := retroRunningTree()
	r := newRetroOutboxRig(t, []record.Issue{root})
	architect := mustClaimToken(t, root.Key, claim.RoleArchitect)
	stored := supervise.Claim{Token: architect, Project: "legion", Tree: root.Tree, TreeEpoch: 1, Issue: root.Key, Role: claim.RoleArchitect,
		Generation: 3, State: supervise.StateFailed, Session: retroArchitectSession, SessionFile: sessionFileOf(retroArchitectSession),
		Failure: supervise.LaunchFailuresRanOut + ": the runtime refuses this launch", FailureCause: supervise.CauseLaunchRefused,
		FailedAt: time.Now().UTC()}
	machine, _, err := createPinnedForTest(t, r.sup, r.ctx, stored)
	if err != nil {
		t.Fatalf("store the failed architect of %s: %v", root.Key, err)
	}
	r.sup.deps.Conns.(*fake.Conns).Register(architect, fake.NewConn())
	var state string
	var exhausted bool
	if err := r.pool.QueryRow(r.ctx, `select state, exhausted_at is not null from claims where issue = $1 and role = $2`,
		root.Key, string(claim.RoleArchitect)).Scan(&state, &exhausted); err != nil || state != string(supervise.StateFailed) || exhausted ||
		!supervise.BudgetRanOut(stored.Failure) {
		t.Fatalf("premise: %s's architect is stored in state %q with exhausted_at set %t and failure %q (%v); want it failed with no "+
			"exhausted_at, on a failure that spent a failure budget", root.Key, state, exhausted, stored.Failure, err)
	}

	engine := workflow.New(r.records, workflow.Config{Project: "legion", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
	booted := &workflowRuntime{pool: r.pool, records: r.records, handlers: []intake.Handler{engine}, log: quietLogger()}
	if err := booted.applyTerminal(r.ctx, stored, supervise.StateFailed); err != nil {
		t.Fatalf("apply the failed fact of the stored claim as the boot does: %v", err)
	}
	enqueueOutbox(t, r.pool, r.records, mustOutboxRow(t, root.Key, record.SuperviseRequest{Op: "start", Tree: root.Tree,
		Role: claim.RoleArchitect, Generation: root.GenerationOf("start", claim.RoleArchitect)}, time.Now()))
	// messagesAndDeaths counts the root's queued Dispatch messages for an assignee and its worker-died notices.
	messagesAndDeaths := func() (messages, died int) {
		t.Helper()
		if err := r.pool.QueryRow(r.ctx, `select
				count(*) filter (where kind = $2 and payload->'assignee_delivery' is not null),
				count(*) filter (where kind = $3 and payload->>'kind' = 'worker-died')
			from outbox where issue = $1`, root.Key, string(record.OutboxKindDispatchMessage), string(record.OutboxKindNotice)).Scan(&messages, &died); err != nil {
			t.Fatalf("count the assignee messages and worker-died notices of %s: %v", root.Key, err)
		}
		return messages, died
	}
	messages, died := messagesAndDeaths()

	if err := r.runner.RunOnce(r.ctx); err != nil {
		t.Fatalf("run the outbox: %v", err)
	}
	machine.Wait()
	if got, held := len(launchesOf(r.rt, architect)), machine.Claim(); got == 0 {
		t.Errorf("the workflow's start of %s's architect, whose stored claim failed with %q, launched it %d times, and its claim is %s "+
			"at generation %d with failure %q; want it launched again", root.Key, stored.Failure, got, held.State, held.Generation, held.Failure)
	}
	if after, _ := messagesAndDeaths(); messages != 0 || after != 0 {
		t.Errorf("%s's outbox held %d Dispatch messages for an assignee after the boot applied the failed fact, and %d after the outbox ran; "+
			"want none: the daemon messages no person about a root architect's claim", root.Key, messages, after)
	}
	if died != 1 {
		t.Errorf("%s's outbox held %d worker-died notices after the boot applied the failed fact, want the root architect's one, "+
			"which waits on its own issue for the architect the start launches", root.Key, died)
	}
}
