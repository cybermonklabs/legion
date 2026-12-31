package daemon

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// TestTheBootStartsTheReleasedRootArchitectOfAClosedTreeOnceForItsRetrosWake gives the root architect of a closed
// tree, which a project release stopped while the tree takes a retro, first to the release's forecast of the next
// boot (bootLeaves) and then to that boot. The daemon's own check before an architect's process starts
// (checkArchitectProcessStart) guards the start, and Dispatch holds the root done, as it holds every closed root.
// The forecast says the boot starts the architect for the retro's wake, and the boot starts its process once. A
// machine keeps the supervisor's Deps it was made with, so the check goes in before the claim's machine is made,
// and the test counts its calls.
func TestTheBootStartsTheReleasedRootArchitectOfAClosedTreeOnceForItsRetrosWake(t *testing.T) {
	t.Parallel()
	root := checkRoot()
	r := newRetroOutboxRig(t, []record.Issue{root})
	board := &outboxDispatch{issue: dispatch.Issue{Key: root.Key, Project: root.Project, Status: root.Status, HandedOver: true}}
	r.runner.dispatch = board
	gate := &workflowRuntime{pool: r.pool, records: r.records, dispatch: board}
	var checks atomic.Int32
	r.sup.deps.CheckProcessStart = func(ctx context.Context, c supervise.Claim) error {
		checks.Add(1)
		return gate.checkArchitectProcessStart(ctx, c)
	}
	machine, token := releaseStoppedClaimOf(r, root, claim.RoleArchitect)
	r.openRetroAfterClose(root, mustClaimToken(t, root.Key, claim.RoleImplementer))

	forecast, err := r.runner.bootLeaves(r.ctx, []store.ProjectReleaseClaim{{Token: token, Tree: root.Tree, Issue: root.Key,
		Role: claim.RoleArchitect, Session: retroAgentSession, State: supervise.StateWorking}})
	if err != nil {
		t.Fatalf("forecast the next boot's start of %s: %v", token, err)
	}
	if starts, unknown := forecast.starts(token); !starts || unknown != "" {
		t.Fatalf("the release forecasts that the next boot starts %s: %t (not known: %q), want it started for the retro's wake",
			token, starts, unknown)
	}

	engine := workflow.New(r.records, workflow.Config{Project: "LEGION", Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour}, quietLogger(), workflowtest.Core)
	if _, err := intake.ApplyFact(r.ctx, r.pool, "daemon", "boot:LEGION:1", intake.DaemonBooted{Boot: 1}, engine); err != nil {
		t.Fatalf("apply the boot: %v", err)
	}
	rows, err := r.runner.listDue(r.ctx, root.Key, []record.OutboxKind{record.OutboxKindSupervise}, time.Now())
	if err != nil {
		t.Fatalf("list %s's rows: %v", root.Key, err)
	}
	if len(rows) != 1 {
		t.Fatalf("the boot queued %+v for %s, want the one retro wake of its architect", rows, root.Key)
	}
	if err := r.runner.execute(r.ctx, rows[0]); err != nil {
		t.Fatalf("the boot's start of %s's architect = %v, want it started", root.Key, err)
	}
	machine.Wait()
	if n := checks.Load(); n == 0 {
		t.Fatal("the premise: the daemon's check before an architect's process starts ran 0 times, want it to guard the boot's start")
	}
	if got := machine.Claim(); got.State == supervise.StateQueued || got.LastStartRow != rows[0].ID {
		t.Fatalf("the architect after the boot's row %d = %s (release mark %t, last start row %d, last start failure %q), want it started by that row",
			rows[0].ID, got.State, got.ProjectReleaseStopped, got.LastStartRow, got.LastStartFailure)
	}
	starts := 0
	for _, method := range []string{"Spawn", "Resume"} {
		for _, call := range r.rt.CallsOf(method) {
			if call.Spec.Claim == token {
				starts++
			}
		}
	}
	if starts != 1 {
		t.Fatalf("the runtime started the process of %s %d times, want once", token, starts)
	}
}

// TestTheStartCheckRefusesAReleasedRootArchitectThatDispatchHoldsDoneOnlyWhereItsIssueRunsInItsWorkflow asks the
// daemon's check before an architect's process starts (checkArchitectProcessStart) about the launch of a root architect a
// project release stopped, with Dispatch holding the root done. Where the local issue still runs in its workflow, the
// launch is the release's restart of the architect, and Dispatch's done refuses it with ErrReleasedArchitectLeft. Where
// the local issue is closed, the launch is a start the boot makes for the closed tree's retro, and Dispatch's done is
// what every closed root holds, so the check lets it start.
func TestTheStartCheckRefusesAReleasedRootArchitectThatDispatchHoldsDoneOnlyWhereItsIssueRunsInItsWorkflow(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		root    record.Issue
		refused bool
	}{
		{name: "the issue runs in its workflow", root: retroRunningTree(), refused: true},
		{name: "the issue is closed", root: checkRoot()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRetroOutboxRig(t, []record.Issue{tc.root})
			board := &outboxDispatch{issue: dispatch.Issue{Key: tc.root.Key, Project: tc.root.Project, Status: "done", HandedOver: true}}
			gate := &workflowRuntime{pool: r.pool, records: r.records, dispatch: board}
			launch := supervise.Claim{Token: mustClaimToken(t, tc.root.Key, claim.RoleArchitect), Project: "legion", Tree: tc.root.Tree,
				Issue: tc.root.Key, Role: claim.RoleArchitect, Generation: 2, State: supervise.StateLaunching, ProjectReleaseStopped: true}
			if !launch.ReleaseStoppedRoot() {
				t.Fatalf("the premise: the launch %+v is of a root architect a project release stopped", launch)
			}
			err := gate.checkArchitectProcessStart(r.ctx, launch)
			if refused := errors.Is(err, supervise.ErrReleasedArchitectLeft); refused != tc.refused || !refused && err != nil {
				t.Fatalf("the check of the launch of %s's architect = %v, want it refused as an architect that left the workflow: %t",
					tc.root.Key, err, tc.refused)
			}
		})
	}
}
