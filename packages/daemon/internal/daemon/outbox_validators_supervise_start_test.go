package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// startIssue is LEGION-208, the root of its own tree, standing at at with status.
func startIssue(at phase.Phase, status string) record.Issue {
	return record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: "LEGION-208", Title: "Work", Phase: at, Generation: 1, Status: status, Rank: "U"}
}

// startRunner records issues and builds the outbox that runs their starts, over a supervisor of
// its own, with the tree of the first admitted and a workspace act that provisions an empty
// directory: what a start that acts needs, so a fence that let a start through fails its case on
// the executor's run rather than on a missing act.
func startRunner(t *testing.T, issues ...record.Issue) (*outbox, *store.Pool, *supervisor) {
	t.Helper()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	for _, issue := range issues {
		putOutboxIssue(t, pool, records, issue)
	}
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	return &outbox{pool: pool, records: records, supervisor: sup, trees: outboxTreeStore(t, pool, issues[0].Tree), tokens: outboxTokens{},
		project: "legion", dispatchProject: "LEGION", stateDir: t.TempDir(), now: time.Now,
		acts: outboxActs{provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
			return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/" + issues[len(issues)-1].Key}, nil
		}}}, pool, sup
}

// startLogged holds s's log to one line of the check that finished the start, msg, carrying each
// of with.
func startLogged(t *testing.T, s *staleRun, msg string, with ...string) {
	t.Helper()
	lines := textLines(s.logs.String(), `msg="`+msg+`"`)
	if len(lines) != 1 {
		t.Fatalf("logged %q, want one line %q; log:\n%s", lines, msg, s.logs.String())
	}
	for _, text := range with {
		if !strings.Contains(lines[0], text) {
			t.Fatalf("logged %q, want it to carry %s", lines[0], text)
		}
	}
}

// startHeld runs row as a lane runs it (execute, then settle) and holds the run to a wait its
// validator answered: an error that is want, no executor run, no drop and the row still in the
// outbox for its retry. It answers the error.
func startHeld(t *testing.T, s *staleRun, runner *outbox, pool *store.Pool, row record.OutboxRow, want error) error {
	t.Helper()
	ctx := context.Background()
	err := runner.execute(ctx, row)
	runner.settle(ctx, row, err)
	if !errors.Is(err, want) {
		t.Fatalf("the start's run = %v, want a wait (%v); log:\n%s", err, want, s.logs.String())
	}
	s.mu.Lock()
	executed := append([]int64(nil), s.executed...)
	s.mu.Unlock()
	if len(executed) != 0 {
		t.Fatalf("the executor ran for rows %v, want the start held by its validator", executed)
	}
	if lines := textLines(s.logs.String(), `msg="outbox row dropped by its validator"`); len(lines) != 0 {
		t.Fatalf("logged %q, want no drop: the start waits", lines)
	}
	var left int
	if err := pool.QueryRow(ctx, "select count(*) from outbox where id = $1", row.ID).Scan(&left); err != nil || left != 1 {
		t.Fatalf("outbox row %d left %d times (read error %v), want it kept for its retry", row.ID, left, err)
	}
	return err
}

// checkerWaiting is root's production check as it waits between looks for its wake (check.WakeAt),
// its look ended, and the checker's wake between looks of it (checkWaitStart).
func checkerWaiting(root record.Issue) (record.ProductionCheck, record.SuperviseRequest) {
	check := openCheck(root, "a-merged-commit")
	check.Generation, check.OpenedGeneration, check.LookOpen = root.Generation, root.Generation, false
	wake := time.Now().Add(time.Hour).UTC().Truncate(time.Microsecond)
	check.WakeAt = &wake
	return check, record.SuperviseRequest{Op: "start", Tree: root.Tree, Role: claim.RoleImplementer, Generation: root.Generation,
		CheckOpenedAt: check.OpenedAt, WakeKind: pods.WakeRoleMessage}
}

// staleSuperviseStartCases is one case for each check that finishes a start before it acts, which
// the start's validator holds (validateStart): each finishes, or waits, before the executor runs.
// Each drop that also owes a settle beyond the decisions its row named — a checker's wake ends its
// rejected resume (finishCheckerWake) — is held to it too, and each keeps the line its check wrote.
func staleSuperviseStartCases(t *testing.T) {
	t.Run("a look's start whose look has ended", func(t *testing.T) {
		t.Parallel()
		root := checkRoot()
		runner, pool, sup := startRunner(t, root)
		check := openCheck(root, "a1b2c3d4")
		check.LookOpen = false
		putProductionCheck(t, pool, runner.records, check)
		suspendedImplementer(t, sup, root, supervise.SuspendedByDaemon)
		var s staleRun
		s.watch(runner)
		row := leasedOutboxRow(t, pool, runner.records, mustOutboxRow(t, root.Key, record.SuperviseRequest{Op: "start", Tree: root.Tree,
			Role: claim.RoleImplementer, Generation: root.Generation, CheckLook: 1, CheckOpenedAt: check.OpenedAt, LookID: checkLookID,
			Task: "Production check of " + root.Key}, time.Now()))
		s.run(t, runner, pool, row, "the look has ended")
		startLogged(t, &s, "production check start finishes without acting", `why="the look has ended"`)
	})

	t.Run("a reassessment's look start waits for its claim's phase work", func(t *testing.T) {
		t.Parallel()
		const merged = "a1b2c3d4a1b2c3d4a1b2c3d4a1b2c3d4a1b2c3d4"
		since := time.Now().Add(-time.Hour).UTC().Truncate(time.Microsecond)
		issue := startIssue(phase.Implementing, "in_progress")
		issue.Generation, issue.NextChange, issue.NextChanges = 2, 2, 1
		issue.NextChangeFollows, issue.NextChangeFollowsRepo = 42, "acme/widgets"
		issue.Merge = record.Merge{Number: 42, Head: "1111111111111111111111111111111111111111", SHA: merged, Base: "main", Repo: "acme/widgets",
			MergedAt: since}
		closeWait, err := json.Marshal(record.StoredWait{Entered: since, NextChange: &record.WaitChange{Generation: 2, Since: since,
			Reasons: []record.WaitReason{{ID: 1, Kind: record.DefectKindProduction, Text: "The page is blank in production.", Head: merged, Since: since}}}})
		if err != nil {
			t.Fatal(err)
		}
		issue.CloseWait = closeWait
		runner, pool, _ := startRunner(t, issue)
		if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
			_, err := runner.records.PutMergeSnapshot(ctx, tx, issue.Key, issue.Merge)
			return err
		}); err != nil {
			t.Fatalf("store the merge the change follows: %v", err)
		}
		check := openCheck(issue, merged)
		check.Generation, check.OpenedGeneration = issue.Generation, issue.Generation
		putProductionCheck(t, pool, runner.records, check)
		// A setup guard: the check is the change's retained-merge reassessment, or the case tests
		// nothing. The implementer's run of the change is the one its seed opened.
		stored := readIssue(t, pool, issue.Key)
		if stored == nil || !check.Reassesses(*stored) {
			t.Fatalf("the check %+v does not reassess %+v, want it the change's retained-merge reassessment", check, stored)
		}
		var s staleRun
		s.watch(runner)
		row := leasedOutboxRow(t, pool, runner.records, mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree,
			Role: claim.RoleImplementer, Generation: issue.Generation, CheckLook: 1, CheckOpenedAt: check.OpenedAt, LookID: checkLookID,
			Task: "Production check of " + issue.Key}, time.Now()))
		_ = startHeld(t, &s, runner, pool, row, supervise.ErrDeliveryPending)
	})

	for _, tc := range []struct {
		name    string
		claimed supervise.ClaimState // "" for no claim
		check   bool
		why     string
	}{
		{name: "a checker's wake of no open check", claimed: supervise.StateSuspended, why: "no matching open check and role"},
		{name: "a checker's wake of a claim no machine supervises", check: true, why: "no supervising machine"},
		{name: "a checker's wake of a failed claim", claimed: supervise.StateFailed, check: true, why: "claim failed or retired"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := checkRoot()
			r := newRetroOutboxRig(t, []record.Issue{root})
			if tc.claimed != "" {
				by := supervise.SuspendedByReleased
				if tc.claimed != supervise.StateSuspended {
					by = ""
				}
				r.claimOf(root, claim.RoleImplementer, tc.claimed, by)
			}
			check, wake := checkerWaiting(root)
			if tc.check {
				putProductionCheck(t, r.pool, r.records, check)
			}
			var s staleRun
			s.watch(r.runner)
			row := leasedOutboxRow(t, r.pool, r.records, mustOutboxRow(t, root.Key, wake, time.Now()))
			s.run(t, r.runner, r.pool, row, tc.why)
			startLogged(t, &s, "outbox checker wake finished without acting", `reason="`+tc.why+`"`)
		})
	}

	t.Run("a retro's start of a run with no record", func(t *testing.T) {
		t.Parallel()
		closed := retroClosedChild()
		r := newRetroOutboxRig(t, []record.Issue{retroRunningTree(), closed})
		_, implementer := r.claimOf(closed, claim.RoleImplementer, supervise.StateSuspended, supervise.SuspendedByDaemon)
		run := r.openRetroAfterClose(closed, implementer)
		var s staleRun
		s.watch(r.runner)
		row := leasedOutboxRow(t, r.pool, r.records, retroStart(t, closed, claim.RoleImplementer, run-1, 0))
		s.run(t, r.runner, r.pool, row, "the issue has no record of the run")
		startLogged(t, &s, "retro start finishes without acting", `why="the issue has no record of the run"`)
	})

	t.Run("a retro's wake of a tree whose last retro ended long ago", func(t *testing.T) {
		t.Parallel()
		root := checkRoot()
		r := newRetroOutboxRig(t, []record.Issue{root})
		r.claimOf(root, claim.RoleArchitect, supervise.StateSuspended, supervise.SuspendedByDaemon)
		run := r.openRetroAfterClose(root, mustClaimToken(t, root.Key, claim.RoleImplementer))
		r.endRetroAfterCloseAt(root, run, time.Now().Add(-time.Hour-time.Minute), record.RetroOutcomePassed, record.RetroEndReport)
		const why = "no retro after a close of the tree is open, and the last one ended over an hour ago"
		var s staleRun
		s.watch(r.runner)
		row := leasedOutboxRow(t, r.pool, r.records, retroWakeRow(t, root, 0))
		s.run(t, r.runner, r.pool, row, why)
		startLogged(t, &s, "retro wake of the root architect finishes without acting", `why="`+why+`"`)
	})

	t.Run("a first message's start of a role no live task runs", func(t *testing.T) {
		t.Parallel()
		issue := startIssue(phase.Implementing, "in_progress")
		runner, pool, _ := startRunner(t, issue)
		runner.engine = workflow.New(runner.records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
		var s staleRun
		s.watch(runner)
		row := leasedOutboxRow(t, pool, runner.records, mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree,
			Role: claim.RoleReviewer, Generation: issue.Generation, WakeKind: pods.WakeRoleMessage,
			WakeDetail: string(mustClaimToken(t, issue.Key, claim.RoleReviewer)), FirstMessage: true}, time.Now()))
		s.run(t, runner, pool, row, "it no longer names a live task role")
		startLogged(t, &s, "first-message start no longer names a live task role; finished without acting")
	})

	t.Run("a wake of a role the daemon took over", func(t *testing.T) {
		t.Parallel()
		issue := startIssue(phase.Implementing, "in_progress")
		runner, pool, sup := startRunner(t, issue)
		machine, _ := suspendedImplementer(t, sup, issue, supervise.SuspendedByDaemon)
		var s staleRun
		s.watch(runner)
		row := leasedOutboxRow(t, pool, runner.records, mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree,
			Role: claim.RoleImplementer, Generation: issue.Generation, WakeKind: pods.WakeRoleMessage}, time.Now()))
		s.run(t, runner, pool, row, "the daemon took over the role it wakes")
		startLogged(t, &s, "outbox wake start of a role the daemon took over; finished without acting")
		if got := machine.Claim(); got.State != supervise.StateSuspended || got.LastStartRow != 0 {
			t.Fatalf("the implementer after the wake = %s with last start %d, want left suspended with no start recorded", got.State, got.LastStartRow)
		}
	})

	t.Run("an exit's wake of a role its own exit no longer holds suspended", func(t *testing.T) {
		t.Parallel()
		issue := startIssue(phase.Implementing, "in_progress")
		runner, pool, sup := startRunner(t, issue)
		// The operator suspended the root's architect after its own exit did: that hold waits for
		// the operator's resume, and the wake's task, which says the exit stopped the session, is no
		// longer true of the claim.
		token := mustClaimToken(t, issue.Key, claim.RoleArchitect)
		machine, _, err := createPinnedForTest(t, sup, context.Background(), supervise.Claim{Token: token, Project: "legion", Tree: issue.Tree, Issue: issue.Key,
			Role: claim.RoleArchitect, Generation: 1, State: supervise.StateSuspended, SuspendedBy: supervise.SuspendedByOperator,
			Session: "ses_architect", SessionFile: "/sessions/architect.jsonl"}, "")
		if err != nil {
			t.Fatalf("create the root's architect, suspended by the operator: %v", err)
		}
		var s staleRun
		s.watch(runner)
		row := leasedOutboxRow(t, pool, runner.records, mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree,
			Role: claim.RoleArchitect, Generation: issue.GenerationOf("start", claim.RoleArchitect), WakeKind: pods.WakeRoleMessage,
			WakeDetail: string(token), Task: workflow.WakeTask(pods.WakeRoleMessage, string(token), workflow.StoppedByExit), ExitWake: true}, time.Now()))
		s.run(t, runner, pool, row, "its own exit no longer holds the role it wakes suspended")
		startLogged(t, &s, "outbox wake start of a role its own exit no longer holds suspended; finished without acting", "suspendedBy=operator")
		if got := machine.Claim(); got.State != supervise.StateSuspended || got.SuspendedBy != supervise.SuspendedByOperator || got.LastStartRow != 0 {
			t.Fatalf("the architect after the wake = %s by %q with last start %d, want left suspended by the operator with no start recorded",
				got.State, got.SuspendedBy, got.LastStartRow)
		}
	})

	t.Run("a start of an issue that has left the workflow", func(t *testing.T) {
		t.Parallel()
		issue := startIssue(phase.Implementing, "done")
		runner, pool, _ := startRunner(t, issue)
		var s staleRun
		s.watch(runner)
		row := leasedOutboxRow(t, pool, runner.records, mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree,
			Role: claim.RoleImplementer, Generation: issue.Generation, Task: "Continue."}, time.Now()))
		s.run(t, runner, pool, row, "its issue has left the workflow")
		startLogged(t, &s, "outbox start of an issue that has left the workflow; finished without acting", "status=done")
	})

	t.Run("a start of the role of a stopped task's step", func(t *testing.T) {
		t.Parallel()
		issue := startIssue(phase.Held, "testing")
		issue.Hold = &record.Hold{From: phase.Testing, Reason: record.HoldTaskStopped}
		runner, pool, _ := startRunner(t, issue)
		var s staleRun
		s.watch(runner)
		row := leasedOutboxRow(t, pool, runner.records, mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree,
			Role: claim.RoleTester, Generation: issue.Generation, Task: "Test it."}, time.Now()))
		s.run(t, runner, pool, row, "it starts the role of a stopped task's step")
		startLogged(t, &s, "outbox start of the role of a stopped task's step; finished without acting", "from=testing")
	})

	t.Run("the first start of a child's own architect waits for its lingering tree", func(t *testing.T) {
		t.Parallel()
		root := checkRoot()
		parent := root.Key
		child := record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
			Tree: root.Key, Parent: &parent, Title: "child", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "V"}
		runner, pool, _ := startRunner(t, root, child)
		var s staleRun
		s.watch(runner)
		row := leasedOutboxRow(t, pool, runner.records, mustOutboxRow(t, child.Key, record.SuperviseRequest{Op: "start", Tree: root.Key,
			Role: claim.RoleArchitect, Generation: child.GenerationOf("start", claim.RoleArchitect)}, time.Now()))
		if err := startHeld(t, &s, runner, pool, row, wait.ErrWaiting); !strings.Contains(err.Error(), "the tree of "+root.Key+" to run again") {
			t.Fatalf("the first start's wait = %v, want it to wait for the tree of %s to run again", err, root.Key)
		}
	})

	t.Run("a start of a member of a lingering tree", func(t *testing.T) {
		t.Parallel()
		root := checkRoot()
		parent := root.Key
		child := record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
			Tree: root.Key, Parent: &parent, Title: "child", Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "V"}
		runner, pool, _ := startRunner(t, root, child)
		var s staleRun
		s.watch(runner)
		row := leasedOutboxRow(t, pool, runner.records, mustOutboxRow(t, child.Key, record.SuperviseRequest{Op: "start", Tree: root.Key,
			Role: claim.RoleTester, Generation: 1, Phase: phase.Testing, Task: "Carry on testing."}, time.Now()))
		s.run(t, runner, pool, row, "its tree lingers")
		startLogged(t, &s, "outbox start of a member of a lingering tree; finished without acting", "tree="+root.Key)
	})

	t.Run("a wait-time start of a wait no run holds", func(t *testing.T) {
		t.Parallel()
		issue := startIssue(phase.Implementing, "in_progress")
		runner, pool, _ := startRunner(t, issue)
		var s staleRun
		s.watch(runner)
		row := leasedOutboxRow(t, pool, runner.records, mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree,
			Role: claim.RoleImplementer, Generation: issue.Generation, WaitID: "wait-1", Task: "Your wait is over."}, time.Now()))
		s.run(t, runner, pool, row, "its wait time is stale")
		startLogged(t, &s, "outbox wait-time start is stale; finished without a launch or delivery", "wait=wait-1")
	})

	t.Run("a resume naming no agent of a claim suspended for another agent's step", func(t *testing.T) {
		t.Parallel()
		r := newAgentStartRig(t, true)
		var s staleRun
		s.watch(r.runner)
		row := leasedOutboxRow(t, r.runner.pool, r.runner.records, mustOutboxRow(t, r.issue.Key, record.SuperviseRequest{Op: "start", Tree: r.issue.Tree,
			Role: claim.RoleImplementer, Phase: phase.Implementing, ResumeTask: true, RuleResume: true, Task: "Continue. Reason: the boot resumed it.",
			Generation: 1}, time.Now()))
		s.run(t, r.runner, r.runner.pool, row, "it names no agent, and its claim is suspended for another agent's step")
		startLogged(t, &s, "outbox resume or wake names no agent and would run a claim the daemon suspended for a step of another agent; finished without acting")
		if c := r.machine.Claim(); c.State != supervise.StateSuspended || !c.StepSuspended {
			t.Fatalf("after the resume the claim is %+v, want it still suspended for its step's own agent", c)
		}
	})

	t.Run("a start naming no agent waits for its step's agent", func(t *testing.T) {
		t.Parallel()
		r := newAgentStartRig(t, true)
		putTwoStepPlan(t, r)
		var s staleRun
		s.watch(r.runner)
		row := leasedOutboxRow(t, r.runner.pool, r.runner.records, mustOutboxRow(t, r.issue.Key, record.SuperviseRequest{Op: "start", Tree: r.issue.Tree,
			Role: claim.RoleImplementer, Phase: phase.Implementing, Entry: 3, Task: "Build the manual.", Generation: 1}, time.Now()))
		_ = startHeld(t, &s, r.runner, r.runner.pool, row, wait.ErrWaiting)
		startLogged(t, &s, "outbox start names no agent and must act on a claim the daemon suspended for the step the issue stands at; waiting for its step's agent start")
	})

	t.Run("a news-only start that reaches no claim", func(t *testing.T) {
		t.Parallel()
		issue := startIssue(phase.Implementing, "in_progress")
		runner, pool, _ := startRunner(t, issue)
		var s staleRun
		s.watch(runner)
		row := leasedOutboxRow(t, pool, runner.records, mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree,
			Role: claim.RoleImplementer, Phase: phase.Implementing, Generation: issue.Generation, News: true}, time.Now()))
		s.run(t, runner, pool, row, "no claim holds the role")
		startLogged(t, &s, "outbox news-only start reaches no claim; finished without acting", `why="no claim holds the role"`)
	})

	t.Run("a first phase's start waits for its tree's closed design gate", func(t *testing.T) {
		t.Parallel()
		issue := startIssue(phase.Implementing, "in_progress")
		runner, pool, _ := startRunner(t, issue)
		runner.gatedSteps = config.DesignGateRootIssues.Steps()
		run := seedEntryRun(t, pool, issue.Key, claim.RoleImplementer, record.RunEntry{Entry: 1, Task: "Implement it.", From: phase.Admitted}, time.Now())
		if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
			return runner.records.PutGate(ctx, tx, record.DesignGate{Issue: issue.Key, Step: record.DesignStepSpec, ArtifactID: "artifact-1", LatestVersion: 1})
		}); err != nil {
			t.Fatalf("register the spec gate, approved at no version: %v", err)
		}
		var s staleRun
		s.watch(runner)
		row := leasedOutboxRow(t, pool, runner.records, mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree,
			Role: claim.RoleImplementer, Phase: phase.Implementing, Generation: issue.Generation, Entry: 1, Task: "Implement it.",
			PlanTask: run.Ref.Task().String(), Claim: run.Claim}, time.Now()))
		if err := startHeld(t, &s, runner, pool, row, wait.ErrWaiting); !strings.Contains(err.Error(), "waits for the design gate of "+issue.Tree) {
			t.Fatalf("the first phase's wait = %v, want it to wait for the design gate of %s", err, issue.Tree)
		}
	})

	t.Run("a news-only start the record owes nothing", func(t *testing.T) {
		t.Parallel()
		issue := startIssue(phase.Implementing, "in_progress")
		runner, pool, sup := startRunner(t, issue)
		launchedClaim(t, sup, issue.Tree, issue.Key, claim.RoleImplementer)
		var s staleRun
		s.watch(runner)
		row := leasedOutboxRow(t, pool, runner.records, mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree,
			Role: claim.RoleImplementer, Phase: phase.Implementing, Generation: issue.Generation, News: true}, time.Now()))
		s.run(t, runner, pool, row, "the record owes it no news")
		startLogged(t, &s, "outbox news-only start finds nothing owed; finished without acting")
	})
}
