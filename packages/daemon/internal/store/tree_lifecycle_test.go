package store

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/lockwaittest"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

const rootIssue, childIssue = "LEGION-208", "LEGION-209"

// seedLingeringRoot is the tree-close state a workflow cleanup reservation binds to: the root's
// issue row lingering at generation after its close, done as its close leaves it (putRunIssue).
func seedLingeringRoot(t *testing.T, store *Store, generation int) {
	t.Helper()
	until := time.Now().Add(time.Hour)
	putRunIssue(t, store, record.Issue{Key: rootIssue, Tree: rootIssue, Project: "LEGION", Title: "root", Phase: phase.Done,
		Generation: uint64(generation), Status: "done", Rank: "A", LingerUntil: &until, LastDispatchSeq: 1})
}

// openLingeringTree is a workflow tree admitted at epoch one whose root now lingers at generation
// one after its close.
func openLingeringTree(t *testing.T, store *Store) {
	t.Helper()
	if _, err := store.OpenTreeLifecycle(context.Background(), "legion", rootIssue, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatalf("open lifecycle of %s: %v", rootIssue, err)
	}
	seedLingeringRoot(t, store, 1)
}

// countingReleaser is a runtime that holds nothing per tree and counts the releases it was asked
// for.
type countingReleaser struct{ calls int }

func (r *countingReleaser) CleanupTree(context.Context, string) error {
	r.calls++
	return nil
}

// A close reserves the tree barrier before any process of the tree exists. The delayed root claim
// cannot persist; confirming the empty cleanup lets only a fresh explicit workflow admission open
// epoch two and write it.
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
	opened, err := store.OpenTreeLifecycle(ctx, "legion", rootIssue, treelifecycle.AuthorityWorkflow)
	if err != nil || opened.Epoch != 2 {
		t.Fatalf("fresh workflow admission = %+v, err %v, want epoch 2", opened, err)
	}
	stale := root
	stale.TreeEpoch = 1
	if err := store.CheckLaunch(ctx, stale); !errors.Is(err, treelifecycle.ErrEpochStale) {
		t.Fatalf("launch of the earlier epoch = %v, want ErrEpochStale", err)
	}
	bound, err := store.AdmitClaim(ctx, root)
	if err != nil || bound.TreeEpoch != 2 {
		t.Fatalf("root claim after confirmed cleanup = %+v, err %v", bound, err)
	}
}

// A workflow close that names a generation its root never lingered at, or none, reserves nothing
// and is no error: the outbox's ordinary fences finish its row, so no boot census has to refuse
// it, and the tree stays open for its claims.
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
	if bound, err := store.AdmitClaim(ctx, c); err != nil || bound.TreeEpoch != 1 {
		t.Fatalf("claim after the unrunnable closes = %+v, err %v; want the open epoch 1", bound, err)
	}
}

// An open retro after a close holds no other issue (INFRA-5602's P8, as its architect ruled), and it
// keeps its agent and its pod: the linger's end applies at its deadline and closes every other
// claim of the tree, but the tree's cleanup is not reserved while that retro is open, since a
// reservation would refuse every launch into the tree and wait for the retro's agent to retire.
// While it is open the retro's agent binds the tree's open epoch, as a woken agent or the root
// architect a finding wakes must; once it has ended the next close reserves the cleanup, which then
// refuses a start as any reservation does.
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
	if err != nil || bound.TreeEpoch != 1 {
		t.Fatalf("the retro's agent while the retro is open = %+v, err %v; want it bound to the open epoch 1", bound, err)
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

// A workflow close cannot select the explicit operator authority by passing a malformed lifecycle
// input. The authority is stored when the authenticated root producer opened the tree, not inferred
// from a zero/sentinel generation at cleanup.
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
	// A zero generation is not an authority tag: the workflow entry point reserves nothing.
	if _, reserved, err := store.ReserveWorkflowTreeCleanup(ctx, "legion", rootIssue, 0); err != nil || reserved {
		t.Fatalf("workflow reserve with generation 0: reserved %t, err %v", reserved, err)
	}
	// Nor can a physical cleanup run without an explicit reserved epoch.
	releaser := &countingReleaser{}
	if err := store.CleanupReservedTree(ctx, "legion", rootIssue, 0, releaser); err == nil || releaser.calls != 0 {
		t.Fatalf("cleanup with epoch 0 = %v after %d releases; want a refusal before any release", err, releaser.calls)
	}
	if lifecycle, err := store.OpenTreeLifecycle(ctx, "legion", rootIssue, treelifecycle.AuthorityWorkflow); err == nil {
		t.Fatalf("workflow open of an operator tree = %+v, want an authority refusal", lifecycle)
	}
}

// A reservation whose transaction commits while a start waits on the shared serializer wins: the
// start is refused with the named cleanup wait once the reservation commits, and writes nothing.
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

// A restart reads the same unconfirmed reservation from Postgres. It still rejects delayed claim
// persistence, and its retry returns the original epoch rather than losing the cleanup marker in a
// runtime-local cache.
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

// Cleanup waits for the tree's running or starting claims. After confirmation, a second cleanup
// releases nothing. A fresh admission rebinds the retained claim token to the next epoch.
func TestReservedCleanupWaitsForEveryClaimAndTheNextEpochRebindsIt(t *testing.T) {
	t.Parallel()
	store := migratedStore(t)
	ctx := context.Background()
	openLingeringTree(t, store)
	c := supervise.Claim{Token: claim.Token("legion-legion-legion-208-architect"), Project: "legion", Tree: rootIssue, Issue: rootIssue, Role: claim.RoleArchitect, State: supervise.StateQueued}
	first, err := store.AdmitClaim(ctx, c)
	if err != nil || first.TreeEpoch != 1 {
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
	if err != nil || second.TreeEpoch != 2 {
		t.Fatalf("reactivated claim = %+v, err %v", second, err)
	}
}

// Only a retry moves a claim to its issue's current tree: a failed claim, or a queued one that has
// launched before, whose session ended. A new claim admitted with a tree other than its issue's
// keeps the tree it was given, as the operator's spawn admits one, and so does a second admission
// of the same row before its launch, as the spawn's revive makes.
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
	if err != nil || moved.Tree != childIssue || moved.TreeEpoch != 1 || stored(c.Token) != childIssue {
		t.Fatalf("a launched queued claim re-admitted after its issue moved = %+v, err %v; want it in %s at epoch 1", moved, err, childIssue)
	}
	failed := supervise.Claim{Token: claim.Token("legion-legion-legion-209-tester"), Project: "legion", Tree: rootIssue, Issue: childIssue,
		Role: claim.RoleTester, State: supervise.StateFailed}
	retried, err := store.AdmitClaim(ctx, failed)
	if err != nil || retried.Tree != childIssue || stored(failed.Token) != childIssue {
		t.Fatalf("a failed claim re-admitted after its issue moved = %+v, err %v; want it in %s", retried, err, childIssue)
	}
}

// Every lifecycle operation takes the project barrier before any lifecycle row. A fact that binds
// work holds the barrier before it needs the lifecycle row. If cleanup took those locks in the
// opposite order, PostgreSQL could abort one transaction.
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

// A caller runs a tree's cleanup until its confirmation commits, not only until its release
// returns. A second cleanup that arrives after the first released the tree, while the first's
// confirmation waits for the project barrier, waits and releases nothing. Were the first to free
// the tree before its confirmation, the second would take the tree, find the reservation still
// unconfirmed once the barrier let it read, and release the tree again; here it would first wait on
// the barrier behind the first's confirmation.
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

	// The first cleanup releases the tree, and a fact takes the project barrier exclusive before the
	// release returns, so the first cleanup's confirmation waits for it.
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

	// The second cleanup arrives while that confirmation is pending.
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

// releaserFunc is a TreeReleaser that runs the function.
type releaserFunc func(ctx context.Context, tree string) error

func (f releaserFunc) CleanupTree(ctx context.Context, tree string) error { return f(ctx, tree) }

// serializerWaiters counts the backends of this test's database, the reader aside, that wait on
// an advisory lock: the project barrier, as waitingOnTheSerializer reads it.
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

// holdSerializerThenLock is the fact side of the lock order: it takes the serializer, waits until
// step is blocked behind it, then locks the row lock names for rootIssue, and only then commits.
// The row lock must not wait on step, and step must succeed once the fact commits.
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
		// A step that waits on the serializer unseen can never answer here: the fact holds the
		// serializer until the deferred Rollback, so the answer is read only if it is there.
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

// IssueSandboxHome is the tree an issue's Sandbox belongs to now, and only while the issue is in that
// tree or can still be admitted into it: a live hand-over fence names the issue's own key; otherwise
// the record's tree, while its lifecycle is open or releasing, or, for a tree never opened, while
// the issue waits in admission's line or lingers after its own close. Every other case is no tree,
// the Sandbox anybody's to delete: a carried child that left the line (backlog, done, its label
// taken off), a fence cancelled or naming a tree the record has moved from, a tree whose cleanup
// confirmed, an issue never recorded.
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
		tree       string // the child's record's tree
		status     string
		handedOver bool
		lingers    bool
		fence      *fence
		lifecycles map[string]string // tree: open, releasing (cleanup started, not confirmed) or confirmed
		want       string
	}{
		{"a child of a live tree", rootIssue, "in_progress", false, false, nil, map[string]string{rootIssue: "open"}, rootIssue},
		{"a child of a tree whose cleanup is releasing", rootIssue, "in_progress", false, false, nil, map[string]string{rootIssue: "releasing"}, rootIssue},
		{"a child of a tree whose cleanup confirmed", rootIssue, "in_progress", false, false, nil, map[string]string{rootIssue: "confirmed"}, ""},
		{"a child whose hand-over is pending", rootIssue, "in_progress", false, false, &fence{tree: rootIssue}, map[string]string{rootIssue: "open"}, childIssue},
		{"a child whose hand-over was cancelled", rootIssue, "in_progress", false, false, &fence{tree: rootIssue, cancelled: true}, map[string]string{rootIssue: "open"}, rootIssue},
		{"a fence its child's record moved away from, to a live tree", otherTree, "in_progress", false, false, &fence{tree: rootIssue}, map[string]string{rootIssue: "open", otherTree: "open"}, otherTree},
		{"a fence its child's record moved away from, to its own tree it left", childIssue, "backlog", true, false, &fence{tree: rootIssue}, map[string]string{rootIssue: "open"}, ""},
		{"a carried child waiting for admission", childIssue, "todo", true, false, nil, map[string]string{rootIssue: "confirmed"}, childIssue},
		{"a carried child admitted into its own tree", childIssue, "in_progress", true, false, nil, map[string]string{childIssue: "open"}, childIssue},
		{"a carried child that left the line for backlog", childIssue, "backlog", true, false, nil, nil, ""},
		{"a carried child closed as done before admission", childIssue, "done", true, false, nil, nil, ""},
		{"a carried child whose label was taken off", childIssue, "todo", false, false, nil, nil, ""},
		{"a carried child that left the line, inside its own linger", childIssue, "done", true, true, nil, nil, childIssue},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// The seed of each case writes the child's plan rows and runs beside its record
			// (putRunIssue), so each case starts from none of them.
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
		})
	}
	if got, err := store.IssueSandboxHome(ctx, "legion", "LEGION-999"); err != nil || got != "" {
		t.Errorf("an issue never recorded: IssueSandboxHome = %q, %v; want no tree", got, err)
	}
}

// The operator's spawn of another project's issue runs in a Sandbox of this project's, labelled
// with that issue and with the spawn's own tree, and the issues table holds the record that
// project's daemon keeps of the issue. That record is no record of this project's, so this
// project reads the Sandbox's home as that of an issue it never recorded, no tree, and the orphan
// sweep deletes the Sandbox once the spawn's own tree is gone, whatever the other project's record
// says of the issue waiting in its line, lingering or being handed over. The other project's
// daemon reads its own record as before.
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
			// The seed of each case writes the issue's plan rows and runs beside its record
			// (putRunIssue), so each case starts from none of them.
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

// A tree that never had a lifecycle (a root that left admission's waiting line before a slot
// opened it) reserves no cleanup at its linger's close: there is nothing for one to release, and
// the outbox's ordinary fences finish the close.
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
