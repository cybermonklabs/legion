package store

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/lockwaittest"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

const rootIssue, childIssue = "LEGION-208", "LEGION-209"

func seedLingeringRoot(t *testing.T, store *Store, generation int) {
	t.Helper()
	until := time.Now().Add(time.Hour)
	putRunIssue(t, store, record.Issue{Key: rootIssue, Tree: rootIssue, Project: "LEGION", Title: "root", Phase: phase.Done,
		Generation: uint64(generation), Status: "done", Rank: "A", LingerUntil: &until, LastDispatchSeq: 1})
}

func openLingeringTree(t *testing.T, store *Store) {
	t.Helper()
	if _, err := store.OpenTreeLifecycle(context.Background(), "legion", rootIssue, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatalf("open lifecycle of %s: %v", rootIssue, err)
	}
	seedLingeringRoot(t, store, 1)
}

func TestRootArchitectCustodyDoesNotWaitOnUnrelatedLegacyTreeLock(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	openLingeringTree(t, st)
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	holder, err := st.Pool().BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	if err := takeExclusiveForTest(ctx, holder); err != nil {
		t.Fatal(err)
	}
	root := supervise.Claim{Token: claim.Token("legion-legion-legion-208-architect"), Project: "legion", Tree: rootIssue,
		Issue: rootIssue, Role: claim.RoleArchitect, State: supervise.StateQueued}
	bound, err := st.AdmitClaim(ctx, root)
	if err != nil || bound.OperatorTree {
		t.Fatalf("bind the original architect while an unrelated legacy transaction holds the barrier: %+v, %v; want it in the workflow's tree", bound, err)
	}
	if err := st.CheckLaunch(ctx, bound); err != nil {
		t.Fatalf("check the original architect's launch while the unrelated transaction holds the barrier: %v", err)
	}
}

func TestRootArchitectCustodyWaitsForItsLifecycleRow(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	openLingeringTree(t, st)
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	holder, err := st.Pool().BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	var pid int32
	if err := holder.QueryRow(ctx, `
		update tree_lifecycles set cleanup_started = true where project = 'legion' and tree = $1 returning pg_backend_pid()
	`, rootIssue).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	root := supervise.Claim{Token: claim.Token("legion-legion-legion-208-architect"), Project: "legion", Tree: rootIssue,
		Issue: rootIssue, Role: claim.RoleArchitect, State: supervise.StateQueued}
	bound := make(chan error, 1)
	go func() {
		_, err := st.AdmitClaim(ctx, root)
		bound <- err
	}()
	locked := testwait.Holds(4*time.Second, testwait.Poll, func() bool {
		var blocked bool
		if err := st.Pool().QueryRow(ctx, `
			select exists (select 1 from pg_locks where not granted and $1 = any(pg_blocking_pids(pid)))
		`, pid).Scan(&blocked); err != nil {
			t.Fatal(err)
		}
		return blocked
	})
	if !locked {
		t.Fatal("the architect did not wait on its own lifecycle row")
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-bound:
		if !errors.Is(err, treelifecycle.ErrCleanupReserved) {
			t.Fatalf("bind after lifecycle row committed: %v, want cleanup reserved", err)
		}
	case <-ctx.Done():
		t.Fatalf("the architect did not finish after the lifecycle row committed: %v", ctx.Err())
	}
}

type countingReleaser struct{ calls int }

func (r *countingReleaser) CleanupTree(context.Context, string) error {
	r.calls++
	return nil
}

func TestCloseFencesADelayedRootClaimUntilAFreshAdmission(t *testing.T) {
	t.Parallel()
	store := migratedStore(t)
	ctx := context.Background()
	openLingeringTree(t, store)
	lifecycle, reserved, err := store.ReserveWorkflowTreeCleanup(ctx, "legion", rootIssue, 1)
	if err != nil || !reserved || lifecycle.Epoch != 1 {
		t.Fatalf("reserve before any claim = %+v, reserved %t, err %v", lifecycle, reserved, err)
	}
	root := supervise.Claim{Token: claim.Token("legion-legion-legion-208-architect"), Project: "legion", Tree: rootIssue, Issue: rootIssue, Role: claim.RoleArchitect, State: supervise.StateQueued}
	if _, err := store.AdmitClaim(ctx, root); !errors.Is(err, treelifecycle.ErrCleanupReserved) || !errors.Is(err, wait.ErrWaiting) {
		t.Fatalf("delayed root claim after reservation = %v, want the reservation's wait", err)
	}
	if err := store.CleanupReservedTree(ctx, "legion", rootIssue, lifecycle.Epoch, &countingReleaser{}); err != nil {
		t.Fatal(err)
	}
	if err := store.CheckLaunch(ctx, root); !errors.Is(err, treelifecycle.ErrLifecycleClosed) {
		t.Fatalf("launch of the delayed root claim once the cleanup is confirmed = %v, want the closed lifecycle's refusal", err)
	}
	opened, err := store.OpenTreeLifecycle(ctx, "legion", rootIssue, treelifecycle.AuthorityWorkflow)
	if err != nil || opened.Epoch != 2 {
		t.Fatalf("fresh workflow admission = %+v, err %v, want epoch 2", opened, err)
	}
	bound, err := store.AdmitClaim(ctx, root)
	if err != nil || bound.OperatorTree {
		t.Fatalf("root claim after confirmed cleanup = %+v, err %v; want it in the workflow's tree opened again", bound, err)
	}
	if err := store.CheckLaunch(ctx, bound); err != nil {
		t.Fatalf("launch of the root claim the fresh admission bound = %v, want none", err)
	}
}

// A claim keeps whether it joined its tree while the operator held it, and no epoch of that tree:
// once the tree is cleaned up and opened again under the other authority, the claim does not launch
// in it.
func TestAClaimDoesNotLaunchInItsTreeOpenedAgainUnderTheOtherAuthority(t *testing.T) {
	t.Parallel()
	store := migratedStore(t)
	ctx := context.Background()
	openLingeringTree(t, store)
	cleanUp := func(when string) {
		t.Helper()
		var lifecycle treelifecycle.Lifecycle
		var reserved bool
		var err error
		if when == "the workflow's tree" {
			lifecycle, reserved, err = store.ReserveWorkflowTreeCleanup(ctx, "legion", rootIssue, 1)
		} else {
			lifecycle, reserved, err = store.ReserveOperatorTreeCleanup(ctx, "legion", rootIssue)
		}
		if err != nil || !reserved {
			t.Fatalf("reserve the cleanup of %s = %+v, reserved %t, err %v", when, lifecycle, reserved, err)
		}
		if err := store.CleanupReservedTree(ctx, "legion", rootIssue, lifecycle.Epoch, &countingReleaser{}); err != nil {
			t.Fatalf("clean up %s: %v", when, err)
		}
	}
	workflow, err := store.AdmitClaim(ctx, supervise.Claim{Token: claim.Token("legion-legion-legion-208-architect"), Project: "legion",
		Tree: rootIssue, Issue: rootIssue, Role: claim.RoleArchitect, State: supervise.StateQueued})
	if err != nil || workflow.OperatorTree {
		t.Fatalf("the workflow's architect = %+v, err %v; want it in the workflow's tree", workflow, err)
	}
	if err := store.CheckLaunch(ctx, workflow); err != nil {
		t.Fatalf("launch of the workflow's architect in the workflow's tree = %v, want none", err)
	}
	cleanUp("the workflow's tree")
	reopened, err := store.OpenTreeLifecycle(ctx, "legion", rootIssue, treelifecycle.AuthorityOperator)
	if err != nil {
		t.Fatalf("the operator opens the tree again: %v", err)
	}
	if err := store.CheckLaunch(ctx, workflow); !errors.Is(err, treelifecycle.ErrLifecycleClosed) {
		t.Fatalf("launch of the workflow's architect in the operator's tree = %v, want the closed lifecycle's refusal", err)
	}
	operator, err := store.AdmitClaim(ctx, supervise.Claim{Token: claim.Token("legion-legion-legion-209-reviewer"), Project: "legion",
		Tree: rootIssue, Issue: childIssue, Role: claim.RoleReviewer, State: supervise.StateQueued})
	if err != nil || !operator.OperatorTree {
		t.Fatalf("the operator's reviewer = %+v, err %v; want it in the operator's tree", operator, err)
	}
	var epoch uint64
	if err := store.Pool().QueryRow(ctx, `select tree_epoch from claims where token = $1`, string(operator.Token)).Scan(&epoch); err != nil || epoch != reopened.Epoch {
		t.Fatalf("the operator's reviewer holds epoch %d (%v), want %d, which a daemon of the release before checks after a rollback", epoch, err, reopened.Epoch)
	}
	if err := store.CheckLaunch(ctx, operator); err != nil {
		t.Fatalf("launch of the operator's reviewer in the operator's tree = %v, want none", err)
	}
	cleanUp("the operator's tree")
	if _, err := store.OpenTreeLifecycle(ctx, "legion", rootIssue, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatalf("the workflow opens the tree again: %v", err)
	}
	if err := store.CheckLaunch(ctx, operator); !errors.Is(err, treelifecycle.ErrLifecycleClosed) {
		t.Fatalf("launch of the operator's reviewer in the workflow's tree = %v, want the closed lifecycle's refusal", err)
	}
}

// The mark that a claim's tree was opened again belongs to that tree: a write that keeps the tree keeps
// it, and a claim moved to its issue's new tree launches there.
func TestAClaimMovedOutOfATreeOpenedAgainLaunchesInItsNewTree(t *testing.T) {
	t.Parallel()
	store := migratedStore(t)
	ctx := context.Background()
	openLingeringTree(t, store)
	worker, err := store.AdmitClaim(ctx, supervise.Claim{Token: claim.Token("legion-legion-legion-209-reviewer"), Project: "legion",
		Tree: rootIssue, Issue: childIssue, Role: claim.RoleReviewer, State: supervise.StateQueued})
	if err != nil {
		t.Fatal(err)
	}
	lifecycle, reserved, err := store.ReserveWorkflowTreeCleanup(ctx, "legion", rootIssue, 1)
	if err != nil || !reserved {
		t.Fatalf("reserve the cleanup of the first tree = %+v, reserved %t, err %v", lifecycle, reserved, err)
	}
	if err := store.CleanupReservedTree(ctx, "legion", rootIssue, lifecycle.Epoch, &countingReleaser{}); err != nil {
		t.Fatal(err)
	}
	const moved = "LEGION-300"
	for _, tree := range []string{rootIssue, moved} {
		if _, err := store.OpenTreeLifecycle(ctx, "legion", tree, treelifecycle.AuthorityWorkflow); err != nil {
			t.Fatalf("open %s: %v", tree, err)
		}
	}
	if _, err := store.PutClaim(ctx, worker); err != nil {
		t.Fatal(err)
	}
	if err := store.CheckLaunch(ctx, worker); !errors.Is(err, treelifecycle.ErrLifecycleClosed) {
		t.Fatalf("launch of the worker still in the tree opened again = %v, want the closed lifecycle's refusal", err)
	}
	worker.Tree = moved
	if _, err := store.PutClaim(ctx, worker); err != nil {
		t.Fatal(err)
	}
	if err := store.CheckLaunch(ctx, worker); err != nil {
		t.Fatalf("launch of the worker moved to %s = %v, want none", moved, err)
	}
}

// A claim that joined an earlier lifetime of the operator's tree neither launches in the tree the
// operator opened again nor stays in it once its issue has moved.
func TestAClaimOfAnEarlierLifetimeOfTheOperatorsTreeNeitherLaunchesNorStaysInIt(t *testing.T) {
	t.Parallel()
	store := migratedStore(t)
	ctx := context.Background()
	if _, err := store.OpenTreeLifecycle(ctx, "legion", rootIssue, treelifecycle.AuthorityOperator); err != nil {
		t.Fatalf("the operator opens the tree: %v", err)
	}
	seedLingeringRoot(t, store, 1)
	reviewer, err := store.AdmitClaim(ctx, supervise.Claim{Token: claim.Token("legion-legion-legion-209-reviewer"), Project: "legion",
		Tree: rootIssue, Issue: childIssue, Role: claim.RoleReviewer, State: supervise.StateQueued})
	if err != nil || !reviewer.OperatorTree {
		t.Fatalf("the operator's reviewer = %+v, err %v; want it in the operator's tree", reviewer, err)
	}
	lifecycle, reserved, err := store.ReserveOperatorTreeCleanup(ctx, "legion", rootIssue)
	if err != nil || !reserved {
		t.Fatalf("reserve the cleanup of the operator's tree = %+v, reserved %t, err %v", lifecycle, reserved, err)
	}
	if err := store.CleanupReservedTree(ctx, "legion", rootIssue, lifecycle.Epoch, &countingReleaser{}); err != nil {
		t.Fatalf("clean up the operator's tree: %v", err)
	}
	if _, err := store.OpenTreeLifecycle(ctx, "legion", rootIssue, treelifecycle.AuthorityOperator); err != nil {
		t.Fatalf("the operator opens the tree again: %v", err)
	}
	if err := store.CheckLaunch(ctx, reviewer); !errors.Is(err, treelifecycle.ErrLifecycleClosed) {
		t.Fatalf("launch of the reviewer of the earlier lifetime = %v, want the closed lifecycle's refusal", err)
	}
	const moved = "LEGION-300"
	if _, err := store.Pool().Exec(ctx, `insert into issues (key, project, tree, title, phase, generation, status, rank, last_dispatch_seq)
		values ($1, 'LEGION', $2, $1, 'implementing', 1, 'in_progress', '', 1)`, childIssue, moved); err != nil {
		t.Fatalf("record %s under %s: %v", childIssue, moved, err)
	}
	if _, err := store.OpenTreeLifecycle(ctx, "legion", moved, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatalf("the workflow opens %s: %v", moved, err)
	}
	reviewer.State = supervise.StateFailed
	retried, err := store.AdmitClaim(ctx, reviewer)
	if err != nil || retried.Tree != moved || retried.OperatorTree {
		t.Fatalf("the retried reviewer = tree %s, operator %t, err %v; want it in its issue's tree %s", retried.Tree, retried.OperatorTree, err, moved)
	}
	if err := store.CheckLaunch(ctx, retried); err != nil {
		t.Fatalf("launch of the retried reviewer in its issue's tree = %v, want none", err)
	}
}

func TestLaunchCheckRefusesAnAlreadyHandedStartAtOrBeforeItsStop(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := migratedStore(t)
	if _, err := st.OpenTreeLifecycle(ctx, "legion", rootIssue, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatal(err)
	}
	const stoppedAt = 58
	c, err := st.AdmitClaim(ctx, supervise.Claim{Token: "legion-legion-legion-209-implementer",
		Project: "legion", Tree: rootIssue, Issue: childIssue, Role: claim.RoleImplementer,
		State: supervise.StateQueued, Generation: 2, ServingGeneration: 2, LastStartRow: stoppedAt - 1})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.pool.Exec(ctx, `update claims set stopped_start_row = $2 where token = $1`, c.Token, stoppedAt); err != nil {
		t.Fatal(err)
	}
	for _, row := range []int64{stoppedAt - 1, stoppedAt} {
		c.LastStartRow = row
		if err := st.CheckLaunch(ctx, c); !errors.Is(err, supervise.ErrStartStopped) {
			t.Errorf("launch check for handed start row %d after stop row %d = %v, want a stopped start", row, stoppedAt, err)
		}
	}
	c.LastStartRow = stoppedAt + 1
	if _, err := st.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	if err := st.CheckLaunch(ctx, c); err != nil {
		t.Fatalf("launch check for newer start row %d: %v", c.LastStartRow, err)
	}
	got, found, err := st.ReadClaim(ctx, c.Token)
	if err != nil || !found || got.StoppedStartRow != stoppedAt {
		t.Fatalf("save from a machine loaded before the stop left stop row %d (found %t, err %v), want %d",
			got.StoppedStartRow, found, err, stoppedAt)
	}
}

func TestACloseOfAGenerationTheRootNeverLingeredAtReservesNothing(t *testing.T) {
	t.Parallel()
	store := migratedStore(t)
	ctx := context.Background()
	openLingeringTree(t, store)
	for _, generation := range []uint64{0, 2, 1 << 63} {
		if lifecycle, reserved, err := store.ReserveWorkflowTreeCleanup(ctx, "legion", rootIssue, generation); err != nil || reserved {
			t.Fatalf("reserve at generation %d = %+v, reserved %t, err %v; want nothing reserved and no error", generation, lifecycle, reserved, err)
		}
	}
	c := supervise.Claim{Token: claim.Token("legion-legion-legion-208-architect"), Project: "legion", Tree: rootIssue, Issue: rootIssue, Role: claim.RoleArchitect, State: supervise.StateQueued}
	if bound, err := store.AdmitClaim(ctx, c); err != nil || bound.OperatorTree {
		t.Fatalf("claim after the unrunnable closes = %+v, err %v; want it in the workflow's open tree", bound, err)
	}
}

func TestACloseReservesNoCleanupWhileARetroAfterTheCloseIsOpen(t *testing.T) {
	t.Parallel()
	store := migratedStore(t)
	ctx := context.Background()
	openLingeringTree(t, store)
	exec := func(what, statement string, args ...any) {
		t.Helper()
		if _, err := store.Pool().Exec(ctx, statement, args...); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	putRunIssue(t, store, record.Issue{Key: childIssue, Tree: rootIssue, Project: "LEGION", Title: "child", Phase: phase.Done, Generation: 1,
		Status: "done", Rank: "B", LastDispatchSeq: 1})
	exec("open the child's retro after its close", `insert into run_retros
		(issue, generation, tree, started_at, retro_started_at, opened_at, bound_at, agent)
		values ($1, 1, $2, now() - interval '2 hours', now() - interval '1 hour', now() - interval '1 hour',
			now() + interval '23 hours', 'legion-legion-legion-209-implementer')`, childIssue, rootIssue)
	agent := supervise.Claim{Token: claim.Token("legion-legion-legion-209-implementer"), Project: "legion", Tree: rootIssue, Issue: childIssue,
		Role: claim.RoleImplementer, State: supervise.StateQueued}

	if lifecycle, reserved, err := store.ReserveWorkflowTreeCleanup(ctx, "legion", rootIssue, 1); err != nil || reserved {
		t.Fatalf("reserve with a retro of the tree open = %+v, reserved %t, err %v; want nothing reserved and no error", lifecycle, reserved, err)
	}
	bound, err := store.AdmitClaim(ctx, agent)
	if err != nil || bound.OperatorTree {
		t.Fatalf("the retro's agent while the retro is open = %+v, err %v; want it in the workflow's open tree", bound, err)
	}

	exec("end the retro", `update run_retros set ended_at = now(), outcome = 'passed', ended_by = 'report' where issue = $1`, childIssue)
	lifecycle, reserved, err := store.ReserveWorkflowTreeCleanup(ctx, "legion", rootIssue, 1)
	if err != nil || !reserved || lifecycle.Epoch != 1 {
		t.Fatalf("reserve once the retro ended = %+v, reserved %t, err %v; want epoch 1 reserved", lifecycle, reserved, err)
	}
	if _, err := store.AdmitClaim(ctx, supervise.Claim{Token: claim.Token("legion-legion-legion-209-tester"), Project: "legion", Tree: rootIssue,
		Issue: childIssue, Role: claim.RoleTester, State: supervise.StateQueued}); !errors.Is(err, treelifecycle.ErrCleanupReserved) {
		t.Fatalf("a start after the reservation = %v, want the reservation's wait", err)
	}
}

func TestMalformedWorkflowCloseCannotSelectOperatorAuthority(t *testing.T) {
	t.Parallel()
	store := migratedStore(t)
	ctx := context.Background()
	if _, err := store.OpenTreeLifecycle(ctx, "legion", rootIssue, treelifecycle.AuthorityOperator); err != nil {
		t.Fatal(err)
	}
	seedLingeringRoot(t, store, 1)
	if _, reserved, err := store.ReserveWorkflowTreeCleanup(ctx, "legion", rootIssue, 1); err == nil || reserved || !strings.Contains(err.Error(), "authority") {
		t.Fatalf("workflow reserve against operator tree: reserved %t, err %v", reserved, err)
	}
	if _, reserved, err := store.ReserveWorkflowTreeCleanup(ctx, "legion", rootIssue, 0); err != nil || reserved {
		t.Fatalf("workflow reserve with generation 0: reserved %t, err %v", reserved, err)
	}
	releaser := &countingReleaser{}
	if err := store.CleanupReservedTree(ctx, "legion", rootIssue, 0, releaser); err == nil || releaser.calls != 0 {
		t.Fatalf("cleanup with epoch 0 = %v after %d releases; want a refusal before any release", err, releaser.calls)
	}
	if lifecycle, err := store.OpenTreeLifecycle(ctx, "legion", rootIssue, treelifecycle.AuthorityWorkflow); err == nil {
		t.Fatalf("workflow open of an operator tree = %+v, want an authority refusal", lifecycle)
	}
}

func TestAReservationThatCommitsFirstRefusesAWaitingStart(t *testing.T) {
	t.Parallel()
	store := migratedStore(t)
	ctx := context.Background()
	if _, err := store.OpenTreeLifecycle(ctx, "legion", rootIssue, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatal(err)
	}
	tx, err := store.pool.BeginTx(pg.InClass(ctx, pg.ClassFacts), pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := treelifecycle.ReserveCleanup(heldForTest(t, ctx), tx, "legion", rootIssue, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatal(err)
	}
	child := supervise.Claim{Token: claim.Token("legion-legion-legion-209-implementer"), Project: "legion", Tree: rootIssue, Issue: childIssue, Role: claim.RoleImplementer, State: supervise.StateQueued}
	admitted := make(chan error, 1)
	go func() {
		_, err := store.AdmitClaim(ctx, child)
		admitted <- err
	}()
	select {
	case err := <-admitted:
		t.Fatalf("the start did not wait for the reservation's serializer: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the start's answer once the reservation committed", admitted); !errors.Is(err, treelifecycle.ErrCleanupReserved) || !errors.Is(err, wait.ErrWaiting) {
		t.Fatalf("start after the reservation committed = %v, want the reservation's wait", err)
	}
	var count int
	if err := store.Pool().QueryRow(ctx, `select count(*) from claims where token = $1`, string(child.Token)).Scan(&count); err != nil || count != 0 {
		t.Fatalf("the refused start left %d claim rows (err %v)", count, err)
	}
}

func TestRestartRetainsTreeCleanupReservation(t *testing.T) {
	t.Parallel()
	store := migratedStore(t)
	ctx := context.Background()
	openLingeringTree(t, store)
	lifecycle, reserved, err := store.ReserveWorkflowTreeCleanup(ctx, "legion", rootIssue, 1)
	if err != nil || !reserved {
		t.Fatalf("reserve = %+v, reserved %t, err %v", lifecycle, reserved, err)
	}
	restarted, err := Open(ctx, store.pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	restarted.Pool().UseProject(testProject)
	t.Cleanup(restarted.Close)
	claim := supervise.Claim{Token: claim.Token("legion-legion-legion-209-implementer"), Project: "legion", Tree: rootIssue, Issue: childIssue, Role: claim.RoleImplementer, State: supervise.StateQueued}
	if _, err := restarted.AdmitClaim(ctx, claim); !errors.Is(err, treelifecycle.ErrCleanupReserved) {
		t.Fatalf("delayed child claim after restart = %v, want the reservation's wait", err)
	}
	retry, resumed, err := restarted.ReserveWorkflowTreeCleanup(ctx, "legion", rootIssue, 1)
	if err != nil || !resumed || retry.Epoch != lifecycle.Epoch {
		t.Fatalf("reservation retry after restart = %+v, resumed %t, err %v", retry, resumed, err)
	}
}

func TestReservedCleanupWaitsForEveryClaimAndTheNextEpochRebindsIt(t *testing.T) {
	t.Parallel()
	store := migratedStore(t)
	ctx := context.Background()
	openLingeringTree(t, store)
	c := supervise.Claim{Token: claim.Token("legion-legion-legion-208-architect"), Project: "legion", Tree: rootIssue, Issue: rootIssue, Role: claim.RoleArchitect, State: supervise.StateQueued}
	first, err := store.AdmitClaim(ctx, c)
	if err != nil {
		t.Fatalf("first claim = %+v, err %v", first, err)
	}
	first.State, first.Generation = supervise.StateLaunching, 1
	if _, err := store.PutClaim(ctx, first); err != nil {
		t.Fatal(err)
	}
	lifecycle, reserved, err := store.ReserveWorkflowTreeCleanup(ctx, "legion", rootIssue, 1)
	if err != nil || !reserved {
		t.Fatalf("reserve = reserved %t, err %v", reserved, err)
	}
	releaser := &countingReleaser{}
	err = store.CleanupReservedTree(ctx, "legion", rootIssue, lifecycle.Epoch, releaser)
	if !errors.Is(err, wait.ErrWaiting) || !strings.Contains(err.Error(), string(c.Token)+":launching") || releaser.calls != 0 {
		t.Fatalf("cleanup with a launching claim = %v after %d releases; want a wait naming it and no release", err, releaser.calls)
	}
	first.State = supervise.StateQueued
	if _, err := store.PutClaim(ctx, first); err != nil {
		t.Fatal(err)
	}
	if err := store.CleanupReservedTree(ctx, "legion", rootIssue, lifecycle.Epoch, releaser); err != nil || releaser.calls != 1 {
		t.Fatalf("cleanup once every claim's session ended = %v after %d releases; want one release and a confirmation", err, releaser.calls)
	}
	if err := store.CleanupReservedTree(ctx, "legion", rootIssue, lifecycle.Epoch, releaser); !errors.Is(err, treelifecycle.ErrLifecycleClosed) || releaser.calls != 1 {
		t.Fatalf("cleanup of a confirmed reservation = %v after %d releases; want the confirmed cleanup's answer and no second release", err, releaser.calls)
	}
	if _, err := store.OpenTreeLifecycle(ctx, "legion", rootIssue, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatal(err)
	}
	if err := store.CleanupReservedTree(ctx, "legion", rootIssue, lifecycle.Epoch, releaser); !errors.Is(err, treelifecycle.ErrLifecycleClosed) || releaser.calls != 1 {
		t.Fatalf("cleanup of epoch %d's reservation once epoch 2 opened = %v after %d releases; want the confirmed cleanup's answer and no second release", lifecycle.Epoch, err, releaser.calls)
	}
	second, err := store.AdmitClaim(ctx, c)
	if err != nil || second.OperatorTree {
		t.Fatalf("reactivated claim = %+v, err %v; want it in the workflow's tree opened again", second, err)
	}
}

func TestAdmissionMovesOnlyARetryToItsIssuesCurrentTree(t *testing.T) {
	t.Parallel()
	store := migratedStore(t)
	ctx := context.Background()
	for _, tree := range []string{rootIssue, childIssue} {
		if _, err := store.OpenTreeLifecycle(ctx, "legion", tree, treelifecycle.AuthorityWorkflow); err != nil {
			t.Fatalf("open lifecycle of %s: %v", tree, err)
		}
	}
	putRunIssue(t, store, record.Issue{Key: childIssue, Tree: childIssue, Project: "LEGION", Title: "child", Phase: phase.Implementing,
		Generation: 1, Status: "in_progress", Rank: "B", LastDispatchSeq: 1, HandedOver: true})
	stored := func(token claim.Token) string {
		t.Helper()
		c, held, err := store.ReadClaim(ctx, token)
		if err != nil || !held {
			t.Fatalf("read claim %s = held %t, err %v", token, held, err)
		}
		return c.Tree
	}
	c := supervise.Claim{Token: claim.Token("legion-legion-legion-209-implementer"), Project: "legion", Tree: rootIssue, Issue: childIssue,
		Role: claim.RoleImplementer, State: supervise.StateQueued}
	fresh, err := store.AdmitClaim(ctx, c)
	if err != nil || fresh.Tree != rootIssue || stored(c.Token) != rootIssue {
		t.Fatalf("a new claim admitted in %s = %+v, err %v; want it kept in the tree it was given", rootIssue, fresh, err)
	}
	revived, err := store.AdmitClaim(ctx, fresh)
	if err != nil || revived.Tree != rootIssue || stored(c.Token) != rootIssue {
		t.Fatalf("the same never-launched claim admitted again = %+v, err %v; want it kept in %s", revived, err, rootIssue)
	}
	retry := revived
	retry.Generation = 1
	moved, err := store.AdmitClaim(ctx, retry)
	if err != nil || moved.Tree != childIssue || stored(c.Token) != childIssue {
		t.Fatalf("a launched queued claim re-admitted after its issue moved = %+v, err %v; want it in %s", moved, err, childIssue)
	}
	failed := supervise.Claim{Token: claim.Token("legion-legion-legion-209-tester"), Project: "legion", Tree: rootIssue, Issue: childIssue,
		Role: claim.RoleTester, State: supervise.StateFailed}
	retried, err := store.AdmitClaim(ctx, failed)
	if err != nil || retried.Tree != childIssue || stored(failed.Token) != childIssue {
		t.Fatalf("a failed claim re-admitted after its issue moved = %+v, err %v; want it in %s", retried, err, childIssue)
	}
}

func TestCleanupStepsTakeTheSerializerBeforeTheirRows(t *testing.T) {
	t.Parallel()
	const lifecycleRow = `select 1 from tree_lifecycles where project = 'legion' and tree = $1 for update`
	t.Run("reservation", func(t *testing.T) {
		store := migratedStore(t)
		ctx := context.Background()
		openLingeringTree(t, store)
		holdSerializerThenLock(t, store, lifecycleRow, func() error {
			_, reserved, err := store.ReserveWorkflowTreeCleanup(ctx, "legion", rootIssue, 1)
			if err == nil && !reserved {
				return errors.New("reserved nothing")
			}
			return err
		})
	})
	t.Run("cleanup", func(t *testing.T) {
		store := migratedStore(t)
		ctx := context.Background()
		openLingeringTree(t, store)
		lifecycle, reserved, err := store.ReserveWorkflowTreeCleanup(ctx, "legion", rootIssue, 1)
		if err != nil || !reserved {
			t.Fatalf("reserve = reserved %t, err %v", reserved, err)
		}
		holdSerializerThenLock(t, store, lifecycleRow, func() error {
			return store.CleanupReservedTree(ctx, "legion", rootIssue, lifecycle.Epoch, &countingReleaser{})
		})
	})
}

func TestACleanupWaitsWhileAnotherCleanupsConfirmationIsPending(t *testing.T) {
	t.Parallel()
	store := migratedStore(t)
	ctx := context.Background()
	openLingeringTree(t, store)
	lifecycle, reserved, err := store.ReserveWorkflowTreeCleanup(ctx, "legion", rootIssue, 1)
	if err != nil || !reserved {
		t.Fatalf("reserve = reserved %t, err %v", reserved, err)
	}
	fact, err := store.Pool().BeginTx(pg.InClass(ctx, pg.ClassFacts), pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = fact.Rollback(ctx) }()

	released, goOn := make(chan struct{}), make(chan struct{})
	firstReleases := 0
	first := make(chan error, 1)
	go func() {
		first <- store.CleanupReservedTree(ctx, "legion", rootIssue, lifecycle.Epoch, releaserFunc(func(context.Context, string) error {
			firstReleases++
			close(released)
			<-goOn
			return nil
		}))
	}()
	select {
	case <-released:
	case err := <-first:
		t.Fatalf("the first cleanup = %v before it released the tree", err)
	case <-testwait.Context(t).Done():
		t.Fatal("the first cleanup neither released the tree nor ended within testwait's span")
	}
	if err := takeExclusiveForTest(ctx, fact); err != nil {
		t.Fatal(err)
	}
	close(goOn)
	if !testwait.Holds(5*time.Second, 20*time.Millisecond, func() bool { return serializerWaiters(t, store) == 1 }) {
		t.Fatal("the first cleanup's confirmation never waited for the project barrier")
	}

	secondReleaser := &countingReleaser{}
	second := make(chan error, 1)
	go func() {
		second <- store.CleanupReservedTree(ctx, "legion", rootIssue, lifecycle.Epoch, secondReleaser)
	}()
	if !testwait.Holds(5*time.Second, 20*time.Millisecond, func() bool { return len(second) > 0 || serializerWaiters(t, store) > 1 }) {
		t.Fatal("the second cleanup neither answered nor waited for the project barrier")
	}
	if len(second) == 0 {
		t.Fatal("the second cleanup waits for the barrier behind the first's pending confirmation, so it took the tree the first had freed before confirming")
	}
	if err := <-second; !errors.Is(err, wait.ErrWaiting) || secondReleaser.calls != 0 {
		t.Fatalf("the second cleanup while the first's confirmation is pending = %v after %d releases; want a wait and no release", err, secondReleaser.calls)
	}

	if err := fact.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the first cleanup's confirmation", first); err != nil || firstReleases != 1 {
		t.Fatalf("the first cleanup after the fact committed = %v after %d releases; want one release and a confirmation", err, firstReleases)
	}
}

type releaserFunc func(ctx context.Context, tree string) error

func (f releaserFunc) CleanupTree(ctx context.Context, tree string) error { return f(ctx, tree) }

func serializerWaiters(t *testing.T, st *Store) int {
	t.Helper()
	var waiters int
	if err := st.Pool().QueryRow(context.Background(), `select count(*) from pg_stat_activity
		where datname = current_database() and pid <> pg_backend_pid()
		and `+lockwaittest.WaitingOn("advisory")).Scan(&waiters); err != nil {
		t.Fatalf("read pg_stat_activity and pg_locks: %v", err)
	}
	return waiters
}

func holdSerializerThenLock(t *testing.T, store *Store, lock string, step func() error) {
	t.Helper()
	ctx := context.Background()
	fact, err := store.Pool().BeginTx(pg.InClass(ctx, pg.ClassFacts), pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = fact.Rollback(ctx) }()
	if err := takeExclusiveForTest(ctx, fact); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- step() }()
	if !testwait.Holds(5*time.Second, 20*time.Millisecond, func() bool { return waitingOnTheSerializer(t, store) }) {
		select {
		case err := <-done:
			t.Fatalf("the cleanup step never waited for the serializer (it returned %v)", err)
		default:
			t.Fatal("the cleanup step was not seen waiting for the serializer, and it has not returned")
		}
	}
	lockCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if _, err := fact.Exec(lockCtx, lock, rootIssue); err != nil {
		t.Fatalf("the fact transaction could not lock the row behind the waiting cleanup step: %v", err)
	}
	if err := fact.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the cleanup step's answer", done); err != nil {
		t.Fatalf("cleanup step after the fact committed: %v", err)
	}
}

func TestIssueSandboxHomeIsATreeTheIssueIsInOrCanStillBeAdmittedInto(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := migratedStore(t)
	const otherTree = "LEGION-300"
	type fence struct {
		tree      string
		cancelled bool
	}
	for _, tc := range []struct {
		name       string
		tree       string
		status     string
		handedOver bool
		lingers    bool
		fence      *fence
		lifecycles map[string]string
		want       string
		rootStatus string
		waits      bool
	}{
		{"a child of a live tree", rootIssue, "in_progress", false, false, nil, map[string]string{rootIssue: "open"}, rootIssue, "", false},
		{"a child of a tree whose cleanup is releasing", rootIssue, "in_progress", false, false, nil, map[string]string{rootIssue: "releasing"}, rootIssue, "", false},
		{"a child of a tree whose cleanup confirmed", rootIssue, "in_progress", false, false, nil, map[string]string{rootIssue: "confirmed"}, "", "", false},
		{"a child whose hand-over is pending", rootIssue, "in_progress", false, false, &fence{tree: rootIssue}, map[string]string{rootIssue: "open"}, childIssue, "", false},
		{"a child whose hand-over was cancelled", rootIssue, "in_progress", false, false, &fence{tree: rootIssue, cancelled: true}, map[string]string{rootIssue: "open"}, rootIssue, "", false},
		{"a child a person closed before its pending hand-over reached Dispatch, in its live tree", rootIssue, "done", false, false,
			&fence{tree: rootIssue}, map[string]string{rootIssue: "open"}, rootIssue, "", false},
		{"a child a person closed before its pending hand-over reached Dispatch, after its tree's cleanup confirmed", rootIssue, "done", false, false,
			&fence{tree: rootIssue}, map[string]string{rootIssue: "confirmed"}, "", "", false},
		{"a fence its child's record moved away from, to a live tree", otherTree, "in_progress", false, false, &fence{tree: rootIssue}, map[string]string{rootIssue: "open", otherTree: "open"}, otherTree, "", false},
		{"a fence its child's record moved away from, to its own tree it left", childIssue, "backlog", true, false, &fence{tree: rootIssue}, map[string]string{rootIssue: "open"}, "", "", false},
		{"a carried child waiting for admission", childIssue, "todo", true, false, nil, map[string]string{rootIssue: "confirmed"}, childIssue, "", true},
		{"a carried child waiting for admission after its own tree's cleanup confirmed", childIssue, "todo", true, false, nil, map[string]string{childIssue: "confirmed"}, childIssue, "", true},
		{"a carried child admitted into its own tree", childIssue, "in_progress", true, false, nil, map[string]string{childIssue: "open"}, childIssue, "", false},
		{"a carried child that left the line for backlog", childIssue, "backlog", true, false, nil, nil, "", "", false},
		{"a carried child closed as done before admission", childIssue, "done", true, false, nil, nil, "", "", false},
		{"a carried child whose label was taken off", childIssue, "todo", false, false, nil, nil, "", "", false},
		{"a carried child that left the line, inside its own linger", childIssue, "done", true, true, nil, nil, childIssue, "", false},
		{"a child whose hand-over was cancelled, of a root that waits for its slot after its tree's cleanup confirmed", rootIssue, "in_progress", false, false,
			&fence{tree: rootIssue, cancelled: true}, map[string]string{rootIssue: "confirmed"}, rootIssue, "todo", true},
		{"a child of a root that waits for its slot and never had a tree", rootIssue, "in_progress", false, false, nil, nil, rootIssue, "todo", true},
		{"a child of a root that left its wait for its slot for backlog", rootIssue, "in_progress", false, false,
			&fence{tree: rootIssue, cancelled: true}, map[string]string{rootIssue: "confirmed"}, "", "backlog", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := store.Pool().Exec(ctx, `truncate handovers, tree_lifecycles, issues, issue_plans, step_starts cascade`); err != nil {
				t.Fatal(err)
			}
			var lingerUntil *time.Time
			if tc.lingers {
				until := time.Now().Add(time.Hour)
				lingerUntil = &until
			}
			putRunIssue(t, store, record.Issue{Key: childIssue, Tree: tc.tree, Project: "LEGION", Title: "child", Phase: phase.Implementing,
				Generation: 2, Status: tc.status, Rank: "B", LastDispatchSeq: 1, HandedOver: tc.handedOver, LingerUntil: lingerUntil})
			if tc.rootStatus != "" {
				putRunIssue(t, store, record.Issue{Key: rootIssue, Tree: rootIssue, Project: "LEGION", Title: "root", Phase: phase.Implementing,
					Generation: 3, Status: tc.rootStatus, Rank: "A", LastDispatchSeq: 3, HandedOver: true})
			}
			if tc.fence != nil {
				if _, err := store.Pool().Exec(ctx, `insert into handovers (issue, tree, linger_generation, cancelled) values ($1, $2, 1, $3)`,
					childIssue, tc.fence.tree, tc.fence.cancelled); err != nil {
					t.Fatal(err)
				}
			}
			for tree, state := range tc.lifecycles {
				if _, err := store.Pool().Exec(ctx, `insert into tree_lifecycles (project, tree, epoch, authority, cleanup_started, cleanup_confirmed_at)
					values ('legion', $1, 1, 'workflow', $2, case when $3 then now() end)`, tree, state != "open", state == "confirmed"); err != nil {
					t.Fatal(err)
				}
			}
			got, err := store.IssueSandboxHome(ctx, "legion", childIssue)
			if err != nil {
				t.Fatalf("IssueSandboxHome: %v", err)
			}
			if got != tc.want {
				t.Errorf("IssueSandboxHome = %q, want %q", got, tc.want)
			}
			homeLive, err := store.TreeLive(ctx, "legion", got)
			if err != nil {
				t.Fatal(err)
			}
			ownLive, err := store.TreeLive(ctx, "legion", childIssue)
			if err != nil {
				t.Fatal(err)
			}
			elsewhere, err := store.IssueRunsElsewhere(ctx, "legion", childIssue, got)
			if err != nil {
				t.Fatal(err)
			}
			want := runtime.IssueHome{Tree: got, TreeLive: homeLive, OwnTreeLive: ownLive, TreeWaits: tc.waits, RunsElsewhere: elsewhere}
			if read, err := store.ReadIssueHome(ctx, "legion", childIssue, "", ""); err != nil || read != want {
				t.Errorf("ReadIssueHome = %+v, %v; want %+v, what the separate reads answer, with TreeWaits %t", read, err, want, tc.waits)
			}
			labelLive, err := store.TreeLive(ctx, "legion", otherTree)
			if err != nil {
				t.Fatal(err)
			}
			outsideRoot, err := store.IssueRunsElsewhere(ctx, "legion", childIssue, rootIssue)
			if err != nil {
				t.Fatal(err)
			}
			want.LabelLive, want.RunsElsewhere = labelLive, outsideRoot
			if read, err := store.ReadIssueHome(ctx, "legion", childIssue, otherTree, rootIssue); err != nil || read != want {
				t.Errorf("ReadIssueHome with tree %s on the label, outside tree %s = %+v, %v; want %+v, what the separate reads answer", otherTree, rootIssue, read, err, want)
			}
		})
	}
	if got, err := store.IssueSandboxHome(ctx, "legion", "LEGION-999"); err != nil || got != "" {
		t.Errorf("an issue never recorded: IssueSandboxHome = %q, %v; want no tree", got, err)
	}
}

func TestIssueSandboxHomeReadsNoRecordAnotherProjectKeepsOfTheIssue(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := migratedStore(t)
	const other = "OTHER-7"
	for _, tc := range []struct {
		name       string
		status     string
		handedOver bool
		lingers    bool
		fence      bool
	}{
		{name: "the other project's record waits in its line", status: "todo", handedOver: true},
		{name: "the other project's record lingers after its close", status: "done", lingers: true},
		{name: "the other project's record is being handed over", status: "in_progress", fence: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := store.Pool().Exec(ctx, `truncate handovers, tree_lifecycles, issues, issue_plans, step_starts cascade`); err != nil {
				t.Fatal(err)
			}
			var lingerUntil *time.Time
			if tc.lingers {
				until := time.Now().Add(time.Hour)
				lingerUntil = &until
			}
			putRunIssue(t, store, record.Issue{Key: other, Tree: other, Project: "OTHER", Title: "root", Phase: phase.Implementing, Generation: 1,
				Status: tc.status, Rank: "B", LastDispatchSeq: 1, HandedOver: tc.handedOver, LingerUntil: lingerUntil})
			if tc.fence {
				if _, err := store.Pool().Exec(ctx, `insert into handovers (issue, tree, linger_generation, cancelled) values ($1, $1, 1, false)`,
					other); err != nil {
					t.Fatal(err)
				}
			}
			if got, err := store.IssueSandboxHome(ctx, "legion", other); err != nil || got != "" {
				t.Errorf("legion's IssueSandboxHome of %s = %q, %v; want no tree: OTHER's record of %s is no record of legion's", other, got, err, other)
			}
			if got, err := store.IssueSandboxHome(ctx, "other", other); err != nil || got != other {
				t.Errorf("OTHER's IssueSandboxHome of %s = %q, %v; want %s from its own record", other, got, err, other)
			}
		})
	}
}

// A move of an issue that takes the exclusive barrier, as each fact does, waits until the act that ActOnIssueHome
// runs on the issue's home has returned, also when it comes from another pool, and the read the act got shows nothing
// of it. So a delete of the issue's Sandbox that the act makes is decided on the home that holds while it is made.
func TestAMoveOfAnIssueWaitsForTheActOnItsHome(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	dsn := migratedStoreTemplate.Clone(t, "legion_store_test")
	open := func() *Store {
		st, err := Open(ctx, dsn)
		if err != nil {
			t.Fatalf("open the cloned database: %v", err)
		}
		st.Pool().UseProject(testProject)
		t.Cleanup(st.Close)
		return st
	}
	holder, writer := open(), open()
	putRunIssue(t, holder, record.Issue{Key: childIssue, Tree: rootIssue, Project: "LEGION", Title: "child", Phase: phase.Implementing,
		Generation: 2, Status: "in_progress", Rank: "B", LastDispatchSeq: 1})
	if _, err := holder.Pool().Exec(ctx, `insert into tree_lifecycles (project, tree, epoch, authority, cleanup_started, cleanup_confirmed_at)
		values ('legion', $1, 1, 'workflow', true, now())`, rootIssue); err != nil {
		t.Fatal(err)
	}
	acting, release, acted := make(chan runtime.IssueHome, 1), make(chan struct{}), make(chan error, 1)
	go func() {
		acted <- holder.ActOnIssueHome(ctx, "legion", childIssue, rootIssue, func(ctx context.Context, read runtime.IssueHome) error {
			acting <- read
			select {
			case <-release:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		})
	}()
	select {
	case read := <-acting:
		if read.Tree != "" {
			t.Fatalf("the act's read of the child's home = %+v, want none: the cleanup of its tree %s is confirmed", read, rootIssue)
		}
	case err := <-acted:
		t.Fatalf("ActOnIssueHome returned before its act ran: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	moved := make(chan error, 1)
	go func() {
		moved <- TransactScoped(ctx, writer.Pool(), "move the child into a tree of its own", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `update issues set tree = key, status = 'todo', handed_over = true where key = $1`, childIssue)
			return err
		})
	}()
	testwait.WithinPolling(t, 10*time.Second, testwait.Poll, "the move to wait for the keys of the act on the child's home", func() bool {
		select {
		case err := <-moved:
			t.Fatalf("the move of the child committed (error %v) while the act on its home still ran: a delete that act makes would meet a home that no longer holds", err)
		default:
		}
		return serializerWaiters(t, holder) == 1
	})
	close(release)
	if err := <-acted; err != nil {
		t.Fatalf("ActOnIssueHome: %v", err)
	}
	if err := <-moved; err != nil {
		t.Fatalf("the move of the child after the act: %v", err)
	}
	if read, err := holder.ReadIssueHome(ctx, "legion", childIssue, "", ""); err != nil || read.Tree != childIssue {
		t.Fatalf("the child's home after the move = %+v, %v; want its own tree %s, which the move gave it once the act returned", read, err, childIssue)
	}
}

func TestRunningTaskBranchesReadsOnlyTheCurrentIssuesRunningSecondaryBranches(t *testing.T) {
	t.Parallel()
	f := newPlanFixture(t, `
insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
	('LEGION-208', 'LEGION-208', 'LEGION', 'root', 'implementing', 2, 'in_progress', 'A', 1),
	('LEGION-209', 'LEGION-208', 'LEGION', 'child', 'implementing', 2, 'in_progress', 'B', 1);
insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at) values
	('LEGION-208', 1, 1, 'owner', 'plan', 'architect', now()),
	('LEGION-208', 2, 1, 'owner', 'plan', 'architect', now()),
	('LEGION-209', 2, 1, 'owner', 'plan', 'architect', now());
insert into plan_tasks (issue, generation, task, plan_version, block_text, state, running_kind, progress, branch) values
	('LEGION-208', 1, 'old', 1, 'old run', 'running', 'step', row(1, '{}'::integer[], 0), 'legion/LEGION-208.old'),
	('LEGION-208', 2, 'sdk', 1, 'sdk', 'running', 'step', row(1, '{}'::integer[], 0), 'legion/LEGION-208.sdk'),
	('LEGION-208', 2, 'docs', 1, 'docs', 'running', 'step', row(1, '{}'::integer[], 0), 'legion/LEGION-208.docs.2'),
	('LEGION-208', 2, 'own', 1, 'issue branch', 'running', 'step', row(1, '{}'::integer[], 0), 'legion/LEGION-208'),
	('LEGION-208', 2, 'blank', 1, 'no branch', 'running', 'step', row(1, '{}'::integer[], 0), ''),
	('LEGION-208', 2, 'finished', 1, 'finished', 'done', '', row(0, '{}'::integer[], 0), 'legion/LEGION-208.finished'),
	('LEGION-209', 2, 'child', 1, 'child work', 'running', 'step', row(1, '{}'::integer[], 0), 'legion/LEGION-209.child');
`)
	ctx := t.Context()
	for _, tc := range []struct {
		project, issue string
		want           []string
	}{
		{"legion", "LEGION-208", []string{"legion/LEGION-208.docs.2", "legion/LEGION-208.sdk"}},
		{"legion", "LEGION-209", []string{"legion/LEGION-209.child"}},
		{"other", "LEGION-208", nil},
	} {
		got, err := f.st.RunningTaskBranches(ctx, tc.project, tc.issue)
		if err != nil || !slices.Equal(got, tc.want) {
			t.Errorf("running task branches for %s/%s = %q, %v, want %q", tc.project, tc.issue, got, err, tc.want)
		}
	}
}

func TestAWorkflowCloseOfATreeNeverOpenedReservesNothing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := migratedStore(t)
	lingered := time.Now().Add(-time.Minute)
	putRunIssue(t, store, record.Issue{Key: rootIssue, Tree: rootIssue, Project: "LEGION", Title: "root", Phase: phase.Done, Generation: 1,
		Status: "backlog", Rank: "A", LastDispatchSeq: 1, HandedOver: true, LingerUntil: &lingered})
	lifecycle, reserved, err := store.ReserveWorkflowTreeCleanup(ctx, "legion", rootIssue, 1)
	if err != nil || reserved {
		t.Fatalf("ReserveWorkflowTreeCleanup of a tree never opened = %+v, %t, %v; want nothing reserved and no error", lifecycle, reserved, err)
	}
}
