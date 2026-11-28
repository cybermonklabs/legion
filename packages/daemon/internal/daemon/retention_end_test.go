package daemon

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// At the end of an issue's retention its suspended and failed claims retire and its workspace on
// the daemon's own host goes, in the row's one run (record.RetentionEnd, decision 17 of
// dispatch://INFRA-4730): the linger expiry the row replaces retired every claim of the issue it
// could stop, a failed one among them, and the workspace's removal waits for each claim of the
// issue to retire, so a failed claim left standing would keep the row waiting for good.
//
// Negative control, run when this was written: with the executor retiring suspended claims alone,
// the failed claim stays failed and the row waits on it.
func TestARetentionEndRetiresTheIssuesFailedClaimsWithItsSuspendedOnes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig := newOneStartRig(t)
	retained := time.Now().Add(-time.Minute)
	issue := readIssue(t, rig.pool, rig.issue.Key)
	issue.Status, issue.DispatchStatus, issue.RetainedUntil = "backlog", "backlog", &retained
	putOutboxIssue(t, rig.pool, record.NewStore(), *issue)
	states := map[claim.Role]supervise.ClaimState{claim.RoleImplementer: supervise.StateSuspended, claim.RolePlanner: supervise.StateFailed}
	machines := map[claim.Role]*supervise.Machine{}
	for role, state := range states {
		token, err := claim.NewToken("legion", issue.Key, role)
		if err != nil {
			t.Fatalf("the %s claim token: %v", role, err)
		}
		locator, err := rig.rt.Spawn(ctx, runtime.SpawnSpec{Claim: token, Role: role})
		if err != nil {
			t.Fatalf("mint the %s claim's locator: %v", role, err)
		}
		machine, _, err := rig.sup.Create(ctx, supervise.Claim{Token: token, Project: "legion", Tree: issue.Tree, Issue: issue.Key,
			Role: role, State: state, Generation: issue.Generation, Locator: &locator}, "")
		if err != nil {
			t.Fatalf("create the %s claim: %v", role, err)
		}
		machine.Wait()
		machines[role] = machine
	}
	var removed []string
	rig.runner.now = time.Now
	rig.runner.remove = func(_ context.Context, working workspace.Workspace, _ sync.Locker) error {
		removed = append(removed, working.Dir)
		return nil
	}
	enqueueOutbox(t, rig.pool, record.NewStore(), mustOutboxRow(t, issue.Key, record.RetentionEnd{}, time.Now()))

	if err := rig.runner.execute(ctx, claimDueOutboxRowOf(t, rig.pool, record.OutboxKindRetentionEnd)); err != nil {
		t.Fatalf("run the retention end: %v", err)
	}
	for role, machine := range machines {
		machine.Wait()
		if got := machine.Claim().State; got != supervise.StateRetired {
			t.Fatalf("the %s claim, %s before the retention ended, is %s after it, want retired", role, states[role], got)
		}
	}
	if len(removed) != 1 {
		t.Fatalf("workspaces removed = %v, want the issue's one", removed)
	}
}

// The end of a retention whose issue owes an open production check waits until the check is
// bound to have ended its last look, the check's bound and a look's (workflow.CheckLookBound), as
// the release before's linger expiry waited, and the row is due again then rather than on the
// outbox's backoff, retried each minute and logged at WARN. The wait's retry is written under a
// lock on the check (retryAfterCheck): where the check closed after the run read it open, the row
// is due at its backoff, not at the bound of a check already closed.
func TestARetentionEndWaitsUntilTheBoundOfTheCheckItOwes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig := newOneStartRig(t)
	now := time.Now().UTC().Truncate(time.Microsecond)
	retained := now.Add(-time.Minute)
	issue := readIssue(t, rig.pool, rig.issue.Key)
	issue.Status, issue.DispatchStatus, issue.RetainedUntil = "backlog", "backlog", &retained
	putOutboxIssue(t, rig.pool, record.NewStore(), *issue)
	check := openCheck(*issue, "a1b2c3d4")
	putProductionCheck(t, rig.pool, record.NewStore(), check)
	rig.runner.now = func() time.Time { return now }
	enqueueOutbox(t, rig.pool, record.NewStore(), mustOutboxRow(t, issue.Key, record.RetentionEnd{}, now))
	bound := check.BoundAt.Add(workflow.CheckLookBound)
	due := func(id int64) time.Time {
		t.Helper()
		var at time.Time
		if err := rig.pool.QueryRow(ctx, `select next_at from outbox where id = $1`, id).Scan(&at); err != nil {
			t.Fatalf("read the retention end: %v", err)
		}
		return at
	}

	row := claimDueOutboxRowOf(t, rig.pool, record.OutboxKindRetentionEnd)
	err := rig.runner.execute(ctx, row)
	if at, named := wait.UntilAt(err); !errors.Is(err, wait.ErrWaiting) || !named || !at.Equal(bound) {
		t.Fatalf("the retention end with the check open = %v, want it to wait until the check's bound and a look's, %s", err, bound)
	}
	if err := rig.runner.retry(ctx, row, err); err != nil {
		t.Fatalf("retry the retention end: %v", err)
	}
	if got := due(row.ID); !got.Equal(bound) {
		t.Fatalf("the retention end is due at %s after its wait, want %s, the check's bound and a look's", got, bound)
	}

	if _, err := rig.pool.Exec(ctx, `update outbox set next_at = $2 where id = $1`, row.ID, now); err != nil {
		t.Fatalf("make the retention end due again: %v", err)
	}
	row = claimDueOutboxRowOf(t, rig.pool, record.OutboxKindRetentionEnd)
	if err := rig.pool.QueryRow(ctx, `select attempts from outbox where id = $1`, row.ID).Scan(&row.Attempts); err != nil {
		t.Fatalf("read the retention end's attempts: %v", err)
	}
	err = rig.runner.execute(ctx, row)
	if _, err := rig.pool.Exec(ctx, `update production_checks set closed_at = $2, outcome = 'recorded', look_open = false where issue = $1`,
		issue.Key, now); err != nil {
		t.Fatalf("close the check: %v", err)
	}
	if err := rig.runner.retry(ctx, row, err); err != nil {
		t.Fatalf("retry the retention end: %v", err)
	}
	if got, want := due(row.ID), now.Add(record.RetryBackoff(row.Attempts)); !got.Equal(want) {
		t.Fatalf("the retention end whose check closed after its run read it open is due at %s, want its backoff %s, not the bound %s", got, want, bound)
	}
}
