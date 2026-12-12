package store

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/lockwaittest"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

const rootIssue, childIssue = "LEGION-208", "LEGION-209"

// seedLingeringRoot is the tree-close state a workflow cleanup reservation binds to: the root's
// issue row lingering at generation after its close.
func seedLingeringRoot(t *testing.T, store *Store, generation int) {
	t.Helper()
	_, err := store.Pool().Exec(context.Background(), `insert into issues
		(key, tree, project, title, phase, generation, status, rank, linger_until, last_dispatch_seq)
		values ($1, $1, 'LEGION', 'root', 'done', $2, 'done', 'A', now() + interval '1 hour', 1)
		on conflict (key) do update set generation = excluded.generation, status = excluded.status,
			phase = excluded.phase, linger_until = excluded.linger_until`, rootIssue, generation)
	if err != nil {
		t.Fatalf("seed lingering root: %v", err)
	}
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

// The work hold's row as a claim's decision reads it (supervise.Store.WorkHoldStands): a tree's
// hold stands while its work_holds row exists, from the close that writes the row to the opening
// that deletes it, and a tree with no row has no hold.
func TestWorkHoldStandsWhileTheTreesRowExists(t *testing.T) {
	t.Parallel()
	store := migratedStore(t)
	ctx := context.Background()
	records := record.NewStore()
	stands := func(tree string) supervise.WorkHoldReading {
		t.Helper()
		got, err := store.WorkHoldStands(ctx, tree, supervise.HoldWork{})
		if err != nil {
			t.Fatalf("read the work hold of %s: %v", tree, err)
		}
		return got
	}
	if got := stands(rootIssue); got != supervise.WorkHoldEnded {
		t.Fatalf("the work hold of %s = %s before its close, want %s", rootIssue, got, supervise.WorkHoldEnded)
	}
	closeWorkHold(t, store, records)
	if got := stands(rootIssue); got != supervise.WorkHoldStands {
		t.Fatalf("the work hold of %s = %s after its close, want %s", rootIssue, got, supervise.WorkHoldStands)
	}
	if got := stands(childIssue); got != supervise.WorkHoldEnded {
		t.Fatalf("the work hold of %s = %s, want %s: no close wrote its row", childIssue, got, supervise.WorkHoldEnded)
	}
	if err := Transact(ctx, store.Pool(), func(ctx context.Context, tx pgx.Tx) error { return records.DeleteWorkHold(ctx, tx, rootIssue) }); err != nil {
		t.Fatalf("open the work hold of %s: %v", rootIssue, err)
	}
	if got := stands(rootIssue); got != supervise.WorkHoldEnded {
		t.Fatalf("the work hold of %s = %s after its opening, want %s", rootIssue, got, supervise.WorkHoldEnded)
	}
}

// The opening deletes the tree's work_holds row and keeps the hold, with what ended it, as the
// record of the tree's last opening (record.Store.OpenWorkHold). The read a claim's decision
// makes (supervise.Store.WorkHoldStands) reads that hold as ended: it answers that the hold does
// not stand, as for a tree with no hold. The record of the opening still names the hold. A close
// after the opening makes the hold stand again.
func TestWorkHoldStandsReadsAnOpenedHoldAsEnded(t *testing.T) {
	t.Parallel()
	store := migratedStore(t)
	ctx := context.Background()
	records := record.NewStore()
	opened := closeWorkHold(t, store, records)
	opened.OpenedAt, opened.Opening = time.Date(2026, 11, 22, 2, 34, 21, 0, time.UTC), "The design gate of LEGION-208 opened."
	if err := Transact(ctx, store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := records.LockWorkHold(ctx, tx, rootIssue); err != nil {
			return err
		}
		return records.OpenWorkHold(ctx, tx, rootIssue, opened.OpenedAt, opened.Opening)
	}); err != nil {
		t.Fatalf("open the work hold of %s: %v", rootIssue, err)
	}

	if got, err := store.WorkHoldStands(ctx, rootIssue, supervise.HoldWork{}); err != nil || got != supervise.WorkHoldEnded {
		t.Fatalf("the read of the opened hold = %s, %v; want %s", got, err, supervise.WorkHoldEnded)
	}
	if err := Transact(ctx, store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		read, err := records.TreeWorkHold(ctx, tx, rootIssue)
		if err == nil && (read == nil || read.Standing() || !reflect.DeepEqual(*read, opened)) {
			t.Fatalf("the tree's record after the opening is %+v, want the opened hold %+v", read, opened)
		}
		return err
	}); err != nil {
		t.Fatalf("read the record of the work hold of %s: %v", rootIssue, err)
	}

	closeWorkHold(t, store, records)
	if got, err := store.WorkHoldStands(ctx, rootIssue, supervise.HoldWork{}); err != nil || got != supervise.WorkHoldStands {
		t.Fatalf("the read after a close that follows the opening = %s, %v; want %s", got, err, supervise.WorkHoldStands)
	}
}

// The read a claim's decision makes with the claim's issue (supervise.Store.WorkHoldStands), on a
// store the daemon handed the workflow's status rule (ReadOutOfWorkflowWith): the tree's hold
// stands over running phase work. Without a current-run open retro, verifying claims remain
// exempt, so a stop must not cut the checking role's look. Done issues and issues moved to
// the backlog are exempt too. A store handed no rule reads the row alone, as a read that names
// no issue does.
func TestWorkHoldStandsOverNoClaimOfAnIssueWhoseWorkDoesNotRunAgain(t *testing.T) {
	t.Parallel()
	store := migratedStore(t)
	ctx := context.Background()
	records := record.NewStore()
	closeWorkHold(t, store, records)
	parent := rootIssue
	put := func(at phase.Phase, status string) {
		t.Helper()
		child := record.Issue{Key: childIssue, Tree: rootIssue, Parent: &parent, Project: "LEGION", Title: "child", Phase: at, Generation: 4,
			Status: status, Rank: "V", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}
		if err := Transact(ctx, store.Pool(), func(ctx context.Context, tx pgx.Tx) error { return records.PutIssue(ctx, tx, child) }); err != nil {
			t.Fatalf("put %s at %s, %s: %v", childIssue, at, status, err)
		}
	}
	read := func(issue string) supervise.WorkHoldReading {
		t.Helper()
		got, err := store.WorkHoldStands(ctx, rootIssue, supervise.HoldWork{Issue: issue})
		if err != nil {
			t.Fatalf("read the work hold of %s over %q: %v", rootIssue, issue, err)
		}
		return got
	}
	put(phase.Verifying, "testing")
	if got := read(childIssue); got != supervise.WorkHoldStands {
		t.Fatalf("a store handed no rule reads the hold over %s in verifying as %s, want %s: the row alone decides", childIssue, got, supervise.WorkHoldStands)
	}
	store.ReadOutOfWorkflowWith(record.OutOfWorkflow)
	for _, tc := range []struct {
		name   string
		at     phase.Phase
		status string
		want   supervise.WorkHoldReading
	}{
		{name: "implementing", at: phase.Implementing, status: "in_progress", want: supervise.WorkHoldStands},
		{name: "waiting in verifying", at: phase.Verifying, status: "testing", want: supervise.WorkHoldIssueLeft},
		{name: "done", at: phase.Done, status: "done", want: supervise.WorkHoldIssueLeft},
		{name: "moved to the backlog", at: phase.Implementing, status: "backlog", want: supervise.WorkHoldIssueLeft},
	} {
		put(tc.at, tc.status)
		if got := read(childIssue); got != tc.want {
			t.Fatalf("%s: the work hold over %s = %s, want %s", tc.name, childIssue, got, tc.want)
		}
		if got := read(""); got != supervise.WorkHoldStands {
			t.Fatalf("%s: the work hold read with no issue = %s, want %s: the row alone decides", tc.name, got, supervise.WorkHoldStands)
		}
	}
}

// closeWorkHold writes the root's issue and the work hold of its tree, closed at version 4, as the
// workflow's close writes the hold, and answers the hold.
func closeWorkHold(t *testing.T, store *Store, records record.Store) record.WorkHold {
	t.Helper()
	ctx := context.Background()
	root := record.Issue{Key: rootIssue, Tree: rootIssue, Project: "LEGION", Title: "root", Phase: "implementing", Generation: 4,
		Status: "in_progress", Rank: "U", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}
	hold := record.WorkHold{Project: "LEGION", Tree: rootIssue, RootGeneration: 4, Step: record.DesignStepSpec,
		ArtifactID: "artifact-208", Version: 4, ClosedAt: time.Date(2026, 11, 21, 0, 2, 54, 0, time.UTC)}
	if err := Transact(ctx, store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutIssue(ctx, tx, root); err != nil {
			return err
		}
		return records.PutWorkHold(ctx, tx, hold)
	}); err != nil {
		t.Fatalf("close the work hold of %s: %v", rootIssue, err)
	}
	return hold
}

// waitingOnALock is whether a backend of the store's database other than the caller's waits for
// a lock another transaction holds, read from pg_locks (lockwaittest.Waiting, whose package
// comment says why not from pg_stat_activity's wait event).
func waitingOnALock(t *testing.T, store *Store) bool {
	t.Helper()
	var waiting bool
	if err := store.Pool().QueryRow(context.Background(), `select exists (select 1 from pg_stat_activity
		where datname = current_database() and pid <> pg_backend_pid() and `+lockwaittest.Waiting+`)`).Scan(&waiting); err != nil {
		t.Fatalf("read pg_stat_activity: %v", err)
	}
	return waiting
}

// The opening's lock on its tree's work hold row (record.Store.LockWorkHold, for update) and the
// read a claim's decision makes of it (supervise.Store.WorkHoldStands, for share) serialize on
// that row. A read asked for while the opening holds the row waits for the opening's commit, and
// once the opening has deleted the row and committed, it reads no row. A read holds nothing once
// it answers, so an opening after it takes the row at once. A read whose deadline passes while the
// opening holds the row answers an error.
func TestWorkHoldStandsWaitsForTheOpeningAndReadsNoRowAfterIt(t *testing.T) {
	t.Parallel()
	store := migratedStore(t)
	ctx := context.Background()
	records := record.NewStore()
	hold := closeWorkHold(t, store, records)
	type read struct {
		got supervise.WorkHoldReading
		err error
	}

	opening, err := store.Pool().BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = opening.Rollback(ctx) }()
	closing, err := records.LockWorkHold(ctx, opening, rootIssue)
	if err != nil || closing == nil || closing.Tree != hold.Tree || closing.Version != hold.Version {
		t.Fatalf("the opening's lock of the work hold of %s = %+v, %v; want the hold %+v", rootIssue, closing, err, hold)
	}
	if err := records.DeleteWorkHold(ctx, opening, rootIssue); err != nil {
		t.Fatal(err)
	}
	reads := make(chan read, 1)
	go func() {
		got, err := store.WorkHoldStands(ctx, rootIssue, supervise.HoldWork{})
		reads <- read{got, err}
	}()
	testwait.Eventually(t, "the read to wait for the opening's lock of the row", func() bool { return waitingOnALock(t, store) })
	select {
	case got := <-reads:
		t.Fatalf("the read answered %+v while the opening held the row, want it to wait for the opening's commit", got)
	default:
	}
	if err := opening.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if got := <-reads; got.err != nil || got.got != supervise.WorkHoldEnded {
		t.Fatalf("the read after the opening committed = %s, %v; want %s", got.got, got.err, supervise.WorkHoldEnded)
	}

	closeWorkHold(t, store, records)
	if got, err := store.WorkHoldStands(ctx, rootIssue, supervise.HoldWork{}); err != nil || got != supervise.WorkHoldStands {
		t.Fatalf("the read of the closed hold = %s, %v; want %s", got, err, supervise.WorkHoldStands)
	}
	quick, cancelQuick := context.WithTimeout(ctx, 10*time.Second)
	defer cancelQuick()
	if err := Transact(quick, store.Pool(), func(_ context.Context, tx pgx.Tx) error {
		if _, err := records.LockWorkHold(quick, tx, rootIssue); err != nil {
			return err
		}
		return records.DeleteWorkHold(quick, tx, rootIssue)
	}); err != nil {
		t.Fatalf("the opening after the read: %v; want it to take the row at once, since the read holds nothing once it answers", err)
	}

	closeWorkHold(t, store, records)
	held, err := store.Pool().BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = held.Rollback(ctx) }()
	if _, err := records.LockWorkHold(ctx, held, rootIssue); err != nil {
		t.Fatal(err)
	}
	bounded, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	defer cancel()
	if got, err := store.WorkHoldStands(bounded, rootIssue, supervise.HoldWork{}); err == nil {
		t.Fatalf("the read past its deadline = %s, no error; want an error", got)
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
	exec("seed the child whose retro is open", `insert into issues
		(key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		values ($1, $2, 'LEGION', 'child', 'done', 1, 'done', 'B', 1)`, childIssue, rootIssue)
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
	tx, err := store.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := treelifecycle.ReserveCleanup(ctx, tx, "legion", rootIssue, treelifecycle.AuthorityWorkflow); err != nil {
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
	if err := <-admitted; !errors.Is(err, treelifecycle.ErrCleanupReserved) || !errors.Is(err, wait.ErrWaiting) {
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

// The reserved cleanup waits, releasing nothing, while any stored claim of the tree has not
// retired; once every claim retired it releases the tree and confirms. A retained claim token is
// then no authority to launch a later tree lifetime: re-admission writes the same token only after
// that confirmation, and its persisted TreeEpoch changes with the newly opened lifecycle.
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
	lifecycle, reserved, err := store.ReserveWorkflowTreeCleanup(ctx, "legion", rootIssue, 1)
	if err != nil || !reserved {
		t.Fatalf("reserve = reserved %t, err %v", reserved, err)
	}
	releaser := &countingReleaser{}
	err = store.CleanupReservedTree(ctx, "legion", rootIssue, lifecycle.Epoch, releaser)
	if !errors.Is(err, wait.ErrWaiting) || !strings.Contains(err.Error(), string(c.Token)+":queued") || releaser.calls != 0 {
		t.Fatalf("cleanup with a queued claim = %v after %d releases; want a wait naming it and no release", err, releaser.calls)
	}
	first.State = supervise.StateRetired
	if err := store.PutClaim(ctx, first); err != nil {
		t.Fatal(err)
	}
	if err := store.CleanupReservedTree(ctx, "legion", rootIssue, lifecycle.Epoch, releaser); err != nil || releaser.calls != 1 {
		t.Fatalf("cleanup once every claim retired = %v after %d releases; want one release and a confirmation", err, releaser.calls)
	}
	if err := store.CleanupReservedTree(ctx, "legion", rootIssue, lifecycle.Epoch, releaser); err == nil || releaser.calls != 1 {
		t.Fatalf("cleanup of a confirmed reservation = %v after %d releases; want a refusal and no second release", err, releaser.calls)
	}
	if _, err := store.OpenTreeLifecycle(ctx, "legion", rootIssue, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatal(err)
	}
	second, err := store.AdmitClaim(ctx, c)
	if err != nil || second.TreeEpoch != 2 {
		t.Fatalf("reactivated claim = %+v, err %v", second, err)
	}
}

// Every lifecycle operation takes the shared apply_fact serializer before any lifecycle row. A
// fact transaction holds that serializer and then locks those rows (admission binding work), so a
// cleanup step that locked a row first and then waited for the serializer would deadlock against
// it and Postgres would abort one of the two.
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

// holdSerializerThenLock is the fact side of the lock order: it takes the serializer, waits until
// step is blocked behind it, then locks the row lock names for rootIssue, and only then commits.
// The row lock must not wait on step, and step must succeed once the fact commits.
func holdSerializerThenLock(t *testing.T, store *Store, lock string, step func() error) {
	t.Helper()
	ctx := context.Background()
	fact, err := store.Pool().BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = fact.Rollback(ctx) }()
	if err := treelifecycle.Serialize(ctx, fact); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- step() }()
	if !testwait.Holds(5*time.Second, 20*time.Millisecond, func() bool { return waitingOnTheSerializer(t, store) }) {
		t.Fatalf("the cleanup step never waited for the serializer (it returned %v)", <-done)
	}
	lockCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if _, err := fact.Exec(lockCtx, lock, rootIssue); err != nil {
		t.Fatalf("the fact transaction could not lock the row behind the waiting cleanup step: %v", err)
	}
	if err := fact.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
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
			if _, err := store.Pool().Exec(ctx, `truncate handovers, tree_lifecycles, issues cascade`); err != nil {
				t.Fatal(err)
			}
			var lingerUntil *time.Time
			if tc.lingers {
				until := time.Now().Add(time.Hour)
				lingerUntil = &until
			}
			if _, err := store.Pool().Exec(ctx, `insert into issues
				(key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, handed_over, linger_until)
				values ($1, $2, 'LEGION', 'child', 'implementing', 2, $3, 'B', 1, $4, $5)`,
				childIssue, tc.tree, tc.status, tc.handedOver, lingerUntil); err != nil {
				t.Fatal(err)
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
			if _, err := store.Pool().Exec(ctx, `truncate handovers, tree_lifecycles, issues cascade`); err != nil {
				t.Fatal(err)
			}
			var lingerUntil *time.Time
			if tc.lingers {
				until := time.Now().Add(time.Hour)
				lingerUntil = &until
			}
			if _, err := store.Pool().Exec(ctx, `insert into issues
				(key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, handed_over, linger_until)
				values ($1, $1, 'OTHER', 'root', 'implementing', 1, $2, 'B', 1, $3, $4)`,
				other, tc.status, tc.handedOver, lingerUntil); err != nil {
				t.Fatal(err)
			}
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
	if _, err := store.Pool().Exec(ctx, `insert into issues
		(key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, handed_over, linger_until)
		values ($1, $1, 'LEGION', 'root', 'done', 1, 'backlog', 'A', 1, true, now() - interval '1 minute')`, rootIssue); err != nil {
		t.Fatal(err)
	}
	lifecycle, reserved, err := store.ReserveWorkflowTreeCleanup(ctx, "legion", rootIssue, 1)
	if err != nil || reserved {
		t.Fatalf("ReserveWorkflowTreeCleanup of a tree never opened = %+v, %t, %v; want nothing reserved and no error", lifecycle, reserved, err)
	}
}
