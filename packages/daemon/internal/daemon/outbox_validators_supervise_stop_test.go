package daemon

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// superviseStopRig is an outbox over the daemon's store (the trees its stop rows read stored
// claims and a release's mark from), with LEGION-208 recorded in testing at generation 1 in a tree
// of its own, no tree lifecycle a close could reserve, and a supervisor that holds no claim until
// a case makes one.
func superviseStopRig(t *testing.T) (*outbox, *store.Pool, *supervisor) {
	t.Helper()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	putOutboxIssue(t, pool, records, record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: "LEGION-208", Title: "Work", Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "U"})
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	return &outbox{pool: pool, records: records, supervisor: sup, trees: outboxTreeStore(t, pool), project: "legion", dispatchProject: "LEGION",
		now: time.Now}, pool, sup
}

// superviseStopClaim makes c the claim of LEGION-208's role c.Role, in c.Tree, as the machine holds it.
func superviseStopClaim(t *testing.T, sup *supervisor, c supervise.Claim) *supervise.Machine {
	t.Helper()
	c.Token, c.Project, c.Issue = mustClaimToken(t, "LEGION-208", c.Role), "legion", "LEGION-208"
	machine, _, err := createPinnedForTest(t, sup, context.Background(), c, "")
	if err != nil {
		t.Fatalf("create the %s's claim in %s: %v", c.Role, c.Tree, err)
	}
	return machine
}

// markRelease marks the idle release of LEGION-208 whose one role stop is row, as its boundary,
// with no claim suspended yet: the stop's fence (store.IssueReleaseStop) answers that it acts.
func markRelease(t *testing.T, pool *store.Pool, row int64) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `insert into issue_releases
		(project, issue, generation, first_row, boundary_row, last_row, started_row, role, suspended, marked_at)
		values ('legion', 'LEGION-208', 1, $1, $1, $1, 0, 'tester', '{}', now())`, row); err != nil {
		t.Fatalf("mark the release of LEGION-208 at row %d: %v", row, err)
	}
}

// oneLine fails unless logs hold msg once: the line the moved check wrote before its move.
func oneLine(t *testing.T, s *staleRun, msg string) {
	t.Helper()
	if lines := textLines(s.logs.String(), `msg="`+msg+`"`); len(lines) != 1 {
		t.Fatalf("logged %q, want one line %q; log:\n%s", lines, msg, s.logs.String())
	}
}

// staleSuperviseStopCases are the stale rows of the supervise kind other than starts, each
// finished by its validator before its executor runs: a pause's stop of a pause that ended; a
// stop of a tree its issue left, with no claim that may run there, a claim that has moved on, or a
// claim that runs nothing there; a look's and a task's retirement with no machine; a suspend and an
// issue close with no machine and no stored claim that may run; a suspend of a claim with nothing
// to stop, and one a turn after its close's check holds; a release that is over, and one with no
// machine or nothing to stop; and a close of the issue's own tree, which reserves nothing, with no
// machine. The other fences of that close are TestAStaleTreeCloseFinishesAfterItsReservationAndClosesNoClaim's.
func staleSuperviseStopCases(t *testing.T) {
	const tree, left = "LEGION-208", "LEGION-207"

	t.Run("a pause stop whose pause has ended", func(t *testing.T) {
		t.Parallel()
		r := newPauseRig(t)
		sup, rt := r.supervisor()
		launchedClaim(t, sup, pauseIssue, pauseIssue, claim.RoleArchitect)
		held := r.pauseLegion()
		r.resume()
		runner := &outbox{pool: r.pool, records: record.NewStore(), supervisor: sup, trees: r.st, project: "legion", dispatchProject: "LEGION", now: time.Now}
		var s staleRun
		s.watch(runner)
		row := leasedOutboxRow(t, r.pool, runner.records, mustOutboxRow(t, pauseIssue, record.SuperviseRequest{Op: "pause_stop", Tree: pauseIssue,
			Role: claim.RoleArchitect, Generation: 1, Pause: held.ID, Reason: "project LEGION is paused"}, time.Now()))
		s.run(t, runner, r.pool, row, "its pause has ended")
		oneLine(t, &s, "outbox pause stop finished without acting: its pause has ended")
		if got := len(rt.CallsOf("Suspend")); got != 0 {
			t.Fatalf("the runtime was asked to stop %d processes, want none", got)
		}
	})

	t.Run("a close of a tree its issue left, where no claim of its role may run", func(t *testing.T) {
		t.Parallel()
		runner, pool, _ := superviseStopRig(t)
		var s staleRun
		s.watch(runner)
		row := leasedOutboxRow(t, pool, runner.records, mustOutboxRow(t, "LEGION-208",
			record.SuperviseRequest{Op: "tree_close", Tree: left, Role: claim.RoleTester, Generation: 1, Linger: 1}, time.Now()))
		s.run(t, runner, pool, row, "no claim of its role may run in the tree its issue left")
	})

	t.Run("a suspend of a tree its issue left, whose claim stands in another tree", func(t *testing.T) {
		t.Parallel()
		runner, pool, sup := superviseStopRig(t)
		machine, _ := sup.Machine(launchedClaim(t, sup, tree, "LEGION-208", claim.RoleTester))
		var s staleRun
		s.watch(runner)
		row := leasedOutboxRow(t, pool, runner.records, mustOutboxRow(t, "LEGION-208",
			record.SuperviseRequest{Op: "suspend", Tree: left, Role: claim.RoleTester, Generation: 1, Reason: "the tree of LEGION-207 lingers"}, time.Now()))
		s.run(t, runner, pool, row, "its claim no longer stands in the tree its issue left")
		if got := machine.Claim().State; got != supervise.StateReady {
			t.Fatalf("the tester after the stale suspend is %s, want it ready: the suspend acts on no claim", got)
		}
	})

	t.Run("a suspend of a tree its issue left, whose claim runs nothing there", func(t *testing.T) {
		t.Parallel()
		runner, pool, sup := superviseStopRig(t)
		superviseStopClaim(t, sup, supervise.Claim{Tree: left, Role: claim.RoleTester, State: supervise.StateQueued})
		var s staleRun
		s.watch(runner)
		row := leasedOutboxRow(t, pool, runner.records, mustOutboxRow(t, "LEGION-208",
			record.SuperviseRequest{Op: "suspend", Tree: left, Role: claim.RoleTester, Generation: 1, Reason: "the tree of LEGION-207 lingers"}, time.Now()))
		s.run(t, runner, pool, row, "its claim runs nothing in the tree its issue left")
	})

	t.Run("a look's retirement with no machine", func(t *testing.T) {
		t.Parallel()
		runner, pool, _ := superviseStopRig(t)
		var s staleRun
		s.watch(runner)
		row := leasedOutboxRow(t, pool, runner.records, mustOutboxRow(t, "LEGION-208", record.SuperviseRequest{Op: "retire_look", Tree: tree,
			Role: claim.RoleTester, CheckLook: 1, CheckOpenedAt: time.Now().Add(-time.Hour)}, time.Now()))
		s.run(t, runner, pool, row, "this daemon supervises no claim of the check's role")
		oneLine(t, &s, "outbox look retirement finished without acting: the store holds no claim of the check's role")
	})

	t.Run("a task's retirement with no machine", func(t *testing.T) {
		t.Parallel()
		runner, pool, _ := superviseStopRig(t)
		var s staleRun
		s.watch(runner)
		row := leasedOutboxRow(t, pool, runner.records, mustOutboxRow(t, "LEGION-208", record.SuperviseRequest{Op: "retire_task", Tree: tree,
			Role: claim.RoleImplementer, Generation: 1, Phase: phase.Implementing, Entry: 1}, time.Now()))
		s.run(t, runner, pool, row, "this daemon supervises no claim of its role")
	})

	t.Run("a suspend with no machine, whose stored claim may not run", func(t *testing.T) {
		t.Parallel()
		runner, pool, _ := superviseStopRig(t)
		var s staleRun
		s.watch(runner)
		row := leasedOutboxRow(t, pool, runner.records, mustOutboxRow(t, "LEGION-208",
			record.SuperviseRequest{Op: "suspend", Tree: tree, Role: claim.RoleTester, Generation: 1, Reason: "LEGION-208 is parked"}, time.Now()))
		s.run(t, runner, pool, row, "no machine supervises its claim, and no stored claim of it may run")
	})

	t.Run("an issue close with no machine, whose stored claim may not run", func(t *testing.T) {
		t.Parallel()
		runner, pool, _ := superviseStopRig(t)
		var s staleRun
		s.watch(runner)
		row := leasedOutboxRow(t, pool, runner.records, mustOutboxRow(t, "LEGION-208",
			record.SuperviseRequest{Op: "issue_close", Tree: tree, Role: claim.RoleTester, Generation: 1, Reason: "the issue is done"}, time.Now()))
		s.run(t, runner, pool, row, "no machine supervises its claim, and no stored claim of it may run")
	})

	t.Run("a suspend of a claim that has failed", func(t *testing.T) {
		t.Parallel()
		runner, pool, sup := superviseStopRig(t)
		superviseStopClaim(t, sup, supervise.Claim{Tree: tree, Role: claim.RoleTester, State: supervise.StateFailed})
		var s staleRun
		s.watch(runner)
		row := leasedOutboxRow(t, pool, runner.records, mustOutboxRow(t, "LEGION-208",
			record.SuperviseRequest{Op: "suspend", Tree: tree, Role: claim.RoleTester, Generation: 1, Reason: "LEGION-208 is parked"}, time.Now()))
		s.run(t, runner, pool, row, "its claim has failed or retired: there is nothing to stop")
	})

	t.Run("a left pod's close's suspend of a claim that started a turn after the close's check", func(t *testing.T) {
		t.Parallel()
		runner, pool, sup := superviseStopRig(t)
		token := launchedClaim(t, sup, tree, "LEGION-208", claim.RoleTester)
		machine, _ := sup.Machine(token)
		if err := machine.Handle(context.Background(), supervise.StreamTurnStart{Claim: token}); err != nil {
			t.Fatalf("start the tester's turn: %v", err)
		}
		checked := machine.Claim().LastTurnStart.Truncate(time.Microsecond).Add(-time.Minute)
		var s staleRun
		s.watch(runner)
		row := leasedOutboxRow(t, pool, runner.records, mustOutboxRow(t, "LEGION-208", record.SuperviseRequest{Op: "suspend", Tree: tree,
			Role: claim.RoleTester, Generation: 1, Reason: "the pod of LEGION-208 is closed", TurnStart: &checked}, time.Now()))
		s.run(t, runner, pool, row, "its claim started a turn after the close's check")
		oneLine(t, &s, "outbox suspend of a left pod's close held: the claim started a turn after the close's check; finished without acting")
		if got := machine.Claim().State; got != supervise.StateWorking {
			t.Fatalf("the tester after the held suspend is %s, want it working: the suspend acts on no claim", got)
		}
	})

	t.Run("a release that is over", func(t *testing.T) {
		t.Parallel()
		runner, pool, _ := superviseStopRig(t)
		var s staleRun
		s.watch(runner)
		row := leasedOutboxRow(t, pool, runner.records, mustOutboxRow(t, "LEGION-208",
			record.SuperviseRequest{Op: "release", Tree: tree, Role: claim.RoleTester, Generation: 1, Reason: "the pod is idle"}, time.Now()))
		s.run(t, runner, pool, row, "the pod's release is over")
		oneLine(t, &s, "outbox release finished without acting: the pod's release is over")
	})

	t.Run("a release with no machine, whose stored claim may not run", func(t *testing.T) {
		t.Parallel()
		runner, pool, _ := superviseStopRig(t)
		var s staleRun
		s.watch(runner)
		row := leasedOutboxRow(t, pool, runner.records, mustOutboxRow(t, "LEGION-208",
			record.SuperviseRequest{Op: "release", Tree: tree, Role: claim.RoleTester, Generation: 1, Reason: "the pod is idle"}, time.Now()))
		markRelease(t, pool, row.ID)
		s.run(t, runner, pool, row, "no machine supervises its claim, and no stored claim of it may run")
	})

	t.Run("a release of a claim that has failed", func(t *testing.T) {
		t.Parallel()
		runner, pool, sup := superviseStopRig(t)
		superviseStopClaim(t, sup, supervise.Claim{Tree: tree, Role: claim.RoleTester, State: supervise.StateFailed})
		var s staleRun
		s.watch(runner)
		row := leasedOutboxRow(t, pool, runner.records, mustOutboxRow(t, "LEGION-208",
			record.SuperviseRequest{Op: "release", Tree: tree, Role: claim.RoleTester, Generation: 1, Reason: "the pod is idle"}, time.Now()))
		markRelease(t, pool, row.ID)
		s.run(t, runner, pool, row, "its claim has failed or retired: there is nothing to release")
	})

	t.Run("a close of the issue's own tree that reserves nothing, with no machine", func(t *testing.T) {
		t.Parallel()
		runner, pool, _ := superviseStopRig(t)
		var s staleRun
		s.watch(runner)
		row := leasedOutboxRow(t, pool, runner.records, mustOutboxRow(t, "LEGION-208",
			record.SuperviseRequest{Op: "tree_close", Tree: tree, Role: claim.RoleTester, Generation: 1, Linger: 1}, time.Now()))
		s.run(t, runner, pool, row, "this daemon supervises no claim of its role")
	})
}

// A supervise row of a tree its issue does not stand in, other than a suspend or a tree close
// (validateLeftTreeStop's), is refused by its validator once the fences that can finish it have let
// it through (superviseTreeMismatch): at the issue's generation a start, a step stop, an issue close
// and a release each fail with the error that names both trees, and no executor runs; at a
// generation the issue has left each is dropped by its generation fence instead, as it was before
// the refusal moved from the executor to the validator.
func TestARowOfATreeItsIssueDoesNotStandInIsRefusedAfterItsFences(t *testing.T) {
	t.Parallel()
	const left = "LEGION-207"
	for _, op := range []record.SuperviseOp{"start", "step_stop", "issue_close", "release"} {
		payload := func(generation uint64) record.SuperviseRequest {
			if op == "start" {
				return record.SuperviseRequest{Op: op, Tree: left, Role: claim.RoleTester, Generation: generation, Task: "Test it."}
			}
			return record.SuperviseRequest{Op: op, Tree: left, Role: claim.RoleTester, Generation: generation, Reason: "the tree of LEGION-207 lingers"}
		}
		t.Run(string(op)+" at the issue's generation", func(t *testing.T) {
			t.Parallel()
			runner, pool, _ := superviseStopRig(t)
			var s staleRun
			s.watch(runner)
			row := leasedOutboxRow(t, pool, runner.records, mustOutboxRow(t, "LEGION-208", payload(1), time.Now()))
			want := fmt.Sprintf("supervise row %d tree %s does not match issue LEGION-208 tree LEGION-208", row.ID, left)
			if err := runner.execute(context.Background(), row); err == nil || err.Error() != want {
				t.Fatalf("the row's run = %v, want %q", err, want)
			}
			s.mu.Lock()
			defer s.mu.Unlock()
			if len(s.executed) != 0 {
				t.Fatalf("the executor ran for rows %v, want row %d refused before it", s.executed, row.ID)
			}
		})
		t.Run(string(op)+" of a generation its issue has left", func(t *testing.T) {
			t.Parallel()
			runner, pool, _ := superviseStopRig(t)
			var s staleRun
			s.watch(runner)
			row := leasedOutboxRow(t, pool, runner.records, mustOutboxRow(t, "LEGION-208", payload(2), time.Now()))
			s.run(t, runner, pool, row, "it serves generation 2, and the issue is at 1")
		})
	}
}
