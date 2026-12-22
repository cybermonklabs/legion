package daemon

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// staleRun is one stale row run as a lane runs it (execute, then settle), with the runner's
// executor seam recording each row whose executor ran.
type staleRun struct {
	mu       sync.Mutex
	executed []int64
	logs     *syncBuffer
}

// watch sets runner's log and executor seam to s's.
func (s *staleRun) watch(runner *outbox) {
	logs, log := watchedLog()
	s.logs, runner.log = logs, log
	runner.beforeExecute = func(row record.OutboxRow) {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.executed = append(s.executed, row.ID)
	}
}

// run executes row and settles what it came to, as the lane does (runRow), and holds the run to a
// drop: no error, no executor, the row gone from the outbox, and one line naming the row, its kind,
// its issue and why.
func (s *staleRun) run(t *testing.T, runner *outbox, pool *store.Pool, row record.OutboxRow, why string) {
	t.Helper()
	ctx := context.Background()
	err := runner.execute(ctx, row)
	runner.settle(ctx, row, err)
	if err != nil {
		t.Fatalf("the stale row's run = %v, want it finished", err)
	}
	s.mu.Lock()
	executed := append([]int64(nil), s.executed...)
	s.mu.Unlock()
	if len(executed) != 0 {
		t.Fatalf("the executor ran for rows %v, want the stale row %d finished before it", executed, row.ID)
	}
	var left int
	if err := pool.QueryRow(ctx, "select count(*) from outbox where id = $1", row.ID).Scan(&left); err != nil || left != 0 {
		t.Fatalf("outbox row %d left %d times (read error %v), want the stale row finished; log:\n%s", row.ID, left, err, s.logs.String())
	}
	want := fmt.Sprintf("row=%d kind=%s issue=%s why=%q", row.ID, row.Kind, row.Issue, why)
	if lines := textLines(s.logs.String(), `msg="outbox row dropped by its validator"`); len(lines) != 1 || !strings.Contains(lines[0], want) || !strings.Contains(lines[0], "level=INFO") {
		t.Fatalf("logged %q, want one INFO line naming %s", lines, want)
	}
}

// leasedRow is outbox row id as the runner holds it once it has leased it.
func leasedRow(t *testing.T, pool *store.Pool, id int64) record.OutboxRow {
	t.Helper()
	var row record.OutboxRow
	if err := pool.QueryRow(context.Background(), "select id, kind, issue, payload, created_at from outbox where id = $1", id).
		Scan(&row.ID, &row.Kind, &row.Issue, &row.Payload, &row.CreatedAt); err != nil {
		t.Fatalf("read outbox row %d: %v", id, err)
	}
	row.LeaseToken = leaseOutboxRow(t, pool, id)
	return row
}

// A row its validator finds no longer owed finishes before its executor runs, with one INFO line
// that names its kind, its issue and why. The cases above are the first validators': a supervise
// start of a generation its issue has left, a start whose step no longer stands, a start of an
// entry its role has left, a session end and an issue close a newer start superseded, a catch-up a
// newer one supersedes, a notice deleted under its lease, a changes request the person's approval
// followed, and an issue branch, a task branch, a close of task pull requests and a merge read of a
// generation their issue has left. Each subtest after them holds one lane of kinds to a case for
// every stale check its validators took from their executors: the lifecycle kinds
// (staleLifecycleCases), the status write (staleStatusCases), the role-message, claim, document,
// record and state kinds (staleMessagesCases), a supervise start (staleSuperviseStartCases), every
// other supervise row (staleSuperviseStopCases), and the board kinds with the held deliveries
// (staleBoardHeldCases). A relayed changes request the person's approval followed is
// TestAChangesRequestRelayedToTheControllerIsNotToldOnceApproved's, and a stale tree close, which
// its validator fences after it tries its tree's cleanup reservation, is
// TestAStaleTreeCloseFinishesAfterItsReservationAndClosesNoClaim's.
func TestAStaleRowIsDroppedByItsValidator(t *testing.T) {
	t.Parallel()
	supervising := func(t *testing.T, issue record.Issue) (*outbox, *store.Pool, *supervisor) {
		t.Helper()
		pool := isolatedOutboxPool(t)
		records := record.NewStore()
		putOutboxIssue(t, pool, records, issue)
		sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
		return &outbox{pool: pool, records: records, supervisor: sup, project: "legion", dispatchProject: "LEGION", now: time.Now}, pool, sup
	}
	issueAt := func(generation uint64, at phase.Phase, status string) record.Issue {
		return record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
			Tree: "LEGION-208", Title: "Work", Phase: at, Generation: generation, Status: status, Rank: "U"}
	}
	start := record.SuperviseRequest{Op: "start", Tree: "LEGION-208", Role: claim.RoleImplementer, Generation: 1, Phase: phase.Implementing,
		Task: "Implement it"}

	t.Run("a start of a generation its issue has left", func(t *testing.T) {
		t.Parallel()
		runner, pool, _ := supervising(t, issueAt(2, phase.Implementing, "in_progress"))
		var s staleRun
		s.watch(runner)
		row := leasedOutboxRow(t, pool, runner.records, mustOutboxRow(t, "LEGION-208", start, time.Now()))
		s.run(t, runner, pool, row, "it serves generation 1, and the issue is at 2")
	})

	t.Run("a start whose step no longer stands", func(t *testing.T) {
		t.Parallel()
		runner, pool, _ := supervising(t, issueAt(1, phase.Testing, "testing"))
		var s staleRun
		s.watch(runner)
		row := leasedOutboxRow(t, pool, runner.records, mustOutboxRow(t, "LEGION-208", start, time.Now()))
		s.run(t, runner, pool, row, "the step its start serves no longer stands")
	})

	t.Run("a session end a newer start superseded", func(t *testing.T) {
		t.Parallel()
		runner, pool, sup := supervising(t, issueAt(1, phase.Testing, "testing"))
		token := launchedClaim(t, sup, "LEGION-208", "LEGION-208", claim.RoleTester)
		machine, found := sup.Machine(token)
		if !found {
			t.Fatal("the launched tester has no machine")
		}
		var s staleRun
		s.watch(runner)
		row := leasedOutboxRow(t, pool, runner.records, mustOutboxRow(t, "LEGION-208",
			record.SuperviseRequest{Op: "end_session", Tree: "LEGION-208", Role: claim.RoleTester, Generation: 1, Reason: "stop"}, time.Now()))
		if err := machine.StartedBy(context.Background(), row.ID+1, nil); err != nil {
			t.Fatalf("start the tester at a row after the session end: %v", err)
		}
		s.run(t, runner, pool, row, "a newer start superseded it")
		if held := machine.View().Claim; held.RunsNothing() {
			t.Fatalf("the tester after the superseded session end is %s; want it running, as the newer start left it", held.State)
		}
	})

	t.Run("a start of an entry its role has left", func(t *testing.T) {
		t.Parallel()
		runner, pool, _ := supervising(t, issueAt(1, phase.Implementing, "in_progress"))
		// The implementer's run now stands on entry 2; the row carries entry 1, of the run its step
		// still serves.
		run := seedEntryRun(t, pool, "LEGION-208", claim.RoleImplementer, record.RunEntry{Entry: 2, Task: "Implement it again."}, time.Now())
		stale := start
		stale.Entry, stale.PlanTask, stale.Claim = 1, run.Ref.Task().String(), run.Claim
		var s staleRun
		s.watch(runner)
		row := leasedOutboxRow(t, pool, runner.records, mustOutboxRow(t, "LEGION-208", stale, time.Now()))
		s.run(t, runner, pool, row, "a later entry of its role superseded it")
	})

	t.Run("an issue close a newer start superseded", func(t *testing.T) {
		t.Parallel()
		runner, pool, sup := supervising(t, issueAt(1, phase.Testing, "testing"))
		token := launchedClaim(t, sup, "LEGION-208", "LEGION-208", claim.RoleTester)
		machine, found := sup.Machine(token)
		if !found {
			t.Fatal("the launched tester has no machine")
		}
		var s staleRun
		s.watch(runner)
		row := leasedOutboxRow(t, pool, runner.records, mustOutboxRow(t, "LEGION-208",
			record.SuperviseRequest{Op: "issue_close", Tree: "LEGION-208", Role: claim.RoleTester, Generation: 1, Reason: "the issue is done"}, time.Now()))
		if err := machine.StartedBy(context.Background(), row.ID+1, nil); err != nil {
			t.Fatalf("start the tester at a row after the close: %v", err)
		}
		s.run(t, runner, pool, row, "a newer start superseded it")
		if held := machine.View().Claim; held.RunsNothing() {
			t.Fatalf("the tester after the superseded close is %s; want it running, as the newer start left it", held.State)
		}
	})

	t.Run("a catch-up a newer one supersedes", func(t *testing.T) {
		t.Parallel()
		d := newCatchUpDelivery(t)
		var s staleRun
		s.watch(d.runner)
		keptCatchUp(t, d.pool, d.records, "LEGION-1", 1, d.now)
		d.write(t, "re-admit the root at generation 2", func(ctx context.Context, tx pgx.Tx) error {
			stored, err := d.records.Issue(ctx, tx, "LEGION-1")
			if err != nil {
				return err
			}
			stored.Generation = 2
			return recordtest.WriteIssue(ctx, tx, d.records, *stored)
		})
		leased, _ := leaseCatchUp(t, d.pool, d.records, "LEGION-1", d.now)
		s.run(t, d.runner, d.pool, leased, "a newer catch-up supersedes it")
		if published := d.publisher.published(); len(published) != 0 {
			t.Fatalf("published %v, want nothing", published)
		}
	})

	t.Run("a notice deleted under its lease", func(t *testing.T) {
		t.Parallel()
		pool := isolatedOutboxPool(t)
		records := record.NewStore()
		noticeTree(t, pool, records, false)
		sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
		runner := &outbox{pool: pool, records: records, supervisor: sup, project: "legion", dispatchProject: "LEGION", now: time.Now, notices: &holderPublisher{}}
		var s staleRun
		s.watch(runner)
		row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, "LEGION-1", record.Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect}, time.Now()))
		if _, err := pool.Exec(context.Background(), "delete from outbox where id = $1", row.ID); err != nil {
			t.Fatalf("delete the notice's row under its lease: %v", err)
		}
		s.run(t, runner, pool, row, "its row was deleted under its lease")
	})

	t.Run("a changes request the person's approval followed", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		pool := isolatedOutboxPool(t)
		records := record.NewStore()
		noticeTree(t, pool, records, false)
		if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			return records.PutGate(ctx, tx, record.DesignGate{Issue: "LEGION-1", Step: record.DesignStepSpec, ArtifactID: "artifact-1", LatestVersion: 3})
		}); err != nil {
			t.Fatalf("register the spec gate at version 3: %v", err)
		}
		reviewed := time.Date(2026, 11, 19, 9, 0, 0, 0, time.UTC)
		steps := config.DesignGateRootIssues.Steps()
		engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: steps}, quietLogger(), workflowtest.Core)
		applyFacts(t, pool, engine, []intake.Fact{intake.DispatchArtifact{Key: "LEGION-1", ArtifactID: "artifact-1", Kind: intake.DispatchArtifactChangesRequested,
			Version: 3, Reason: "name the rollback path", Actor: alice, Mark: record.EventMark{Seq: 8, At: reviewed}}})
		request := soleNoticeRow(t, pool, "design-changes-requested")
		applyFacts(t, pool, engine, []intake.Fact{intake.DispatchArtifact{Key: "LEGION-1", ArtifactID: "artifact-1", Kind: intake.DispatchArtifactApproved,
			Version: 3, Actor: alice, Mark: record.EventMark{Seq: 9, At: reviewed.Add(5 * time.Minute)}}})
		sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
		architectClaim(t, sup, "LEGION-1", supervise.StateWorking)
		publisher := &holderPublisher{}
		runner := &outbox{pool: pool, records: records, notices: publisher, supervisor: sup, trees: outboxTreeStore(t, pool), project: "legion",
			dispatchProject: "LEGION", gatedSteps: steps, now: time.Now}
		var s staleRun
		s.watch(runner)
		s.run(t, runner, pool, leasedRow(t, pool, request.id), "the person's approval followed the changes request")
		if published := architectNotices(t, publisher); len(published) != 0 {
			t.Fatalf("published %v to the architect, want nothing", published)
		}
	})

	for _, tc := range []struct {
		name    string
		payload record.OutboxPayload
		why     string
	}{
		{"an issue branch of a generation its issue has left", record.IssueBranch{Generation: 1}, "it serves generation 1, and the issue is at 2"},
		{"a task branch of a generation its issue has left", record.TaskBranch{Generation: 1, Task: "T1", Attempt: 1}, "it serves generation 1, and the issue is at 2"},
		{"a close of task pull requests of a generation its issue has left", record.TaskPullRequestsClose{Generation: 1, Numbers: []int{7}, Comment: "Closed."},
			"it serves generation 1, and the issue is at 2"},
		{"a merge read of a generation its issue has left", record.MergeRead{Issue: "LEGION-208", Generation: 1, Requester: claim.RoleArchitect, Request: "merged?"},
			"its issue's generation moved"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			runner, pool, _ := supervising(t, issueAt(2, phase.Implementing, "in_progress"))
			// A merge read asks Dispatch nothing before its validator drops it; a call would panic.
			runner.dispatch = unusedDispatch{}
			var s staleRun
			s.watch(runner)
			row := leasedOutboxRow(t, pool, runner.records, mustOutboxRow(t, "LEGION-208", tc.payload, time.Now()))
			s.run(t, runner, pool, row, tc.why)
		})
	}
	t.Run("lifecycle", func(t *testing.T) { t.Parallel(); staleLifecycleCases(t) })
	t.Run("status", func(t *testing.T) { t.Parallel(); staleStatusCases(t) })
	t.Run("messages", func(t *testing.T) { t.Parallel(); staleMessagesCases(t) })
	t.Run("superviseStart", func(t *testing.T) { t.Parallel(); staleSuperviseStartCases(t) })
	t.Run("superviseStop", func(t *testing.T) { t.Parallel(); staleSuperviseStopCases(t) })
	t.Run("boardHeld", func(t *testing.T) { t.Parallel(); staleBoardHeldCases(t) })
}

// unusedDispatch is a Dispatch client no call reaches: each of its methods panics.
type unusedDispatch struct{ dispatch.Client }

// A tree close is held to its fences by its validator after it tries to reserve its tree's
// cleanup (validateTreeClose): a close that reserved is its executor's to finish whatever the
// fences say (reservedTreeClose). Where the tree holds no reservation the close can take, each
// fence finishes the close before its executor runs, with its own line and the runner's drop line,
// and closes no claim, and each case leaves the other fence passing, so it is the one that holds
// the claim:
//
//   - a close of an earlier generation (superviseFences) of a root that still lingers at the
//     generation the close names, in a tree with no lifecycle to reserve (a root that left
//     admission's waiting line before its tree was opened), so the linger's rule would act;
//   - a close of a linger that has ended (workflow.StopActs) at the issue's own generation, in an
//     admitted tree whose root lingers at no generation, as a re-admission leaves it.
func TestAStaleTreeCloseFinishesAfterItsReservationAndClosesNoClaim(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		generation uint64
		lingering  bool
		admitted   bool
		close      record.SuperviseRequest
		line       string
		why        string
	}{
		{name: "a close of an earlier generation", generation: 2, lingering: true,
			close: record.SuperviseRequest{Op: "tree_close", Tree: "LEGION-208", Role: claim.RoleTester, Generation: 1, Linger: 2},
			line:  "outbox supervise row serves an earlier generation; finished without acting", why: "it serves generation 1, and the issue is at 2"},
		{name: "a close of a linger that has ended", generation: 1, admitted: true,
			close: record.SuperviseRequest{Op: "tree_close", Tree: "LEGION-208", Role: claim.RoleTester, Generation: 1, Linger: 1},
			line:  "outbox tree close of a linger that has ended; finished without acting", why: "the linger it closes has ended"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Project: "LEGION", Tree: "LEGION-208", Title: "Work", Phase: phase.Testing, Generation: tc.generation, Status: "testing", Rank: "U"}
			if tc.lingering {
				until := time.Now().Add(time.Hour)
				issue.LingerUntil = &until
			}
			putOutboxIssue(t, pool, records, issue)
			var admitted []string
			if tc.admitted {
				admitted = []string{"LEGION-208"}
			}
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			runner := &outbox{pool: pool, records: records, supervisor: sup, trees: outboxTreeStore(t, pool, admitted...), project: "legion",
				dispatchProject: "LEGION", now: time.Now}
			token := launchedClaim(t, sup, "LEGION-208", "LEGION-208", claim.RoleTester)
			machine, found := sup.Machine(token)
			if !found {
				t.Fatal("the launched tester has no machine")
			}
			var s staleRun
			s.watch(runner)
			row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, "LEGION-208", tc.close, time.Now()))
			err := runner.execute(ctx, row)
			runner.settle(ctx, row, err)
			if err != nil {
				t.Fatalf("the stale tree close's run = %v, want it finished", err)
			}
			s.mu.Lock()
			executed := append([]int64(nil), s.executed...)
			s.mu.Unlock()
			if len(executed) != 0 {
				t.Fatalf("the executor ran for rows %v, want the stale close finished before it", executed)
			}
			var left int
			if err := pool.QueryRow(ctx, "select count(*) from outbox where id = $1", row.ID).Scan(&left); err != nil || left != 0 {
				t.Fatalf("outbox row %d left %d times (read error %v), want the stale close finished; log:\n%s", row.ID, left, err, s.logs.String())
			}
			if held := machine.View().Claim; held.RunsNothing() {
				t.Fatalf("the tester after the stale tree close is %s; want it running: the close acts on no claim", held.State)
			}
			if lines := textLines(s.logs.String(), `msg="`+tc.line+`"`); len(lines) != 1 {
				t.Fatalf("logged %q, want one line %q; log:\n%s", lines, tc.line, s.logs.String())
			}
			want := fmt.Sprintf("row=%d kind=%s issue=%s why=%q", row.ID, row.Kind, row.Issue, tc.why)
			if lines := textLines(s.logs.String(), `msg="outbox row dropped by its validator"`); len(lines) != 1 || !strings.Contains(lines[0], want) {
				t.Fatalf("logged %q, want one validator drop naming %s: a tree close that reserved nothing is held to its fences by its validator", lines, want)
			}
			var started bool
			if err := pool.QueryRow(ctx, `select coalesce((select cleanup_started from tree_lifecycles where project = 'legion' and tree = $1), false)`,
				tc.close.Tree).Scan(&started); err != nil || started {
				t.Fatalf("the stale close's tree cleanup started = %t (read error %v), want no reservation", started, err)
			}
		})
	}
}

// A look's start is held to its check (checkLookHolds), not to its issue's generation: its
// validator holds it to the check alone, as it holds every start that is no workflowStart to its
// own record (validateStart), and the executor starts the look of an open check whatever
// generation its row was queued at. Were the validator to hold it to the generation
// (superviseFences), the row would be dropped and the implementer never resumed.
func TestALooksStartIsHeldToItsCheckNotToItsIssuesGeneration(t *testing.T) {
	t.Parallel()
	pool, records, root := isolatedOutboxPool(t), record.NewStore(), checkRoot()
	root.Generation = 2
	putOutboxIssue(t, pool, records, root)
	check := openCheck(root, "first")
	check.Generation = root.Generation
	putProductionCheck(t, pool, records, check)
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	machine, _ := queuedImplementer(t, sup, root)
	runner := &outbox{pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(),
		handlers: []intake.Handler{&outboxFactHandler{}}, now: time.Now,
		acts: outboxActs{provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
			return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/" + root.Key}, nil
		}}}
	var s staleRun
	s.watch(runner)
	start := mustOutboxRow(t, root.Key, record.SuperviseRequest{Op: "start", Tree: root.Tree, Role: check.Role, Generation: root.Generation - 1,
		CheckLook: 1, CheckOpenedAt: check.OpenedAt, LookID: check.CurrentLookID(), Task: "Production check of " + root.Key}, time.Now())
	start.ID = 58
	if err := runner.execute(t.Context(), start); err != nil {
		t.Fatal(err)
	}
	if lines := textLines(s.logs.String(), `msg="outbox row dropped by its validator"`); len(lines) != 0 {
		t.Fatalf("logged %q, want the look's start of an open check to reach its executor", lines)
	}
	if got := machine.Claim(); got.LastStartRow != 58 || len(rt.CallsOf("Resume")) != 1 {
		t.Fatalf("implementer after the look's start = %s with last start %d and %d resumes, want one resume from row 58", got.State, got.LastStartRow, len(rt.CallsOf("Resume")))
	}
}

// A retro start is held to its retro (retroHolds), not to its issue's generation: the start of
// run 1's open retro, queued at generation 1, still reaches the implementer of a closed issue that
// now stands at generation 2, since a closed issue takes the task of any run's retro
// (record.RetroTaskHolds). Were the validator to hold it to the generation (superviseFences), the
// row would be dropped and the implementer never resumed.
func TestARetroStartIsHeldToItsRetroNotToItsIssuesGeneration(t *testing.T) {
	t.Parallel()
	closed := retroClosedChild()
	closed.Generation = 2
	r := newRetroOutboxRig(t, []record.Issue{retroRunningTree(), closed})
	var s staleRun
	s.watch(r.runner)
	machine, token := r.claimOf(closed, claim.RoleImplementer, supervise.StateQueued)
	earlier := closed
	earlier.Generation = 1
	run := r.openRetroAfterClose(earlier, token)
	if err := r.runner.execute(r.ctx, retroStart(t, earlier, claim.RoleImplementer, run, 71)); err != nil {
		t.Fatalf("the retro start of run %d at generation 2 = %v, want the implementer resumed", run, err)
	}
	if lines := textLines(s.logs.String(), `msg="outbox row dropped by its validator"`); len(lines) != 0 {
		t.Fatalf("logged %q, want the retro's start held to its retro", lines)
	}
	if got := machine.Claim(); got.LastStartRow != 71 || got.RunsNothing() {
		t.Fatalf("the implementer after the retro start = %s with last start %d, want resumed by row 71", got.State, got.LastStartRow)
	}
	heldRetroTask(t, machine, 71, earlier, run)
}
