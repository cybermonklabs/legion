package main

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// textTreePartitionOf reports whether text_trees has an attached partition named for version.
func textTreePartitionOf(t *testing.T, database *store.Store, version int) bool {
	t.Helper()
	partitions, err := store.TextTreePartitions(context.Background(), database.Pool)
	if err != nil {
		t.Fatalf("read the partitions of text_trees: %v", err)
	}
	for _, p := range partitions {
		if p.Name == fmt.Sprintf("text_trees_v%d", version) && !p.DetachPending {
			return true
		}
	}
	return false
}

// holdTextTreesParent holds SHARE UPDATE EXCLUSIVE on text_trees itself, not its partitions, as a
// retention's detach or FINALIZE in another process does, until release is called or t ends. An
// ensure's ATTACH waits for it. The caller calls release on the test goroutine, the only one that
// uses the holder's connection.
func holdTextTreesParent(t *testing.T, database *store.Store) (release func()) {
	t.Helper()
	ctx := context.Background()
	holder, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = holder.Close(context.Background()) })
	held, err := holder.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := held.Exec(ctx, `lock table only public.text_trees in share update exclusive mode`); err != nil {
		t.Fatalf("hold text_trees: %v", err)
	}
	released := false
	release = func() {
		if !released {
			released = true
			_ = held.Rollback(context.Background())
		}
	}
	t.Cleanup(release)
	return release
}

// The boot makes the partition of this build's display-tree version, trying again after a lock
// timeout: a lock on text_trees that ends a second and a half into the boot's window holds it back
// that long, and then it makes the partition. The boot's ensure runs on a goroutine of its own; the
// lock's holder stays on the test goroutine, which releases it and then reads the ensure's result.
func TestTheBootMakesThisVersionsPartitionOnceALockOnTextTreesEnds(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	version := pmdoc.DisplayTreeVersionNow()
	const held = 1500 * time.Millisecond
	release := holdTextTreesParent(t, database)

	type ensureResult struct {
		err  error
		took time.Duration
	}
	result := make(chan ensureResult, 1)
	began := time.Now()
	go func() {
		err := ensureTextTreePartitionAtBoot(context.Background(), database.Pool, version, textTreePartitionBootWindow)
		result <- ensureResult{err, time.Since(began)}
	}()
	time.Sleep(held)
	release()
	ensured := <-result
	if ensured.err != nil {
		t.Fatalf("the boot's ensure under a lock released after %s answered %v, want it to make the partition", held, ensured.err)
	}
	if ensured.took < held {
		t.Errorf("the boot's ensure returned after %s, before the lock on text_trees was released at %s", ensured.took, held)
	}
	if !textTreePartitionOf(t, database, version) {
		t.Errorf("text_trees has no partition of version %d after the boot's ensure", version)
	}
}

// A lock on text_trees that outlasts the boot's window ends the ensure with the lock timeout, which
// the boot logs before it serves; it makes no partition, and the store path makes it later.
func TestTheBootsEnsureEndsWithTheLockTimeoutAtTheEndOfItsWindow(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	version := pmdoc.DisplayTreeVersionNow()
	holdTextTreesParent(t, database)
	const window = 1500 * time.Millisecond

	began := time.Now()
	err := ensureTextTreePartitionAtBoot(context.Background(), database.Pool, version, window)
	took := time.Since(began)
	if !store.IsLockNotAvailable(err) {
		t.Errorf("the boot's ensure under a lock that outlasts its window answered %v, want the lock timeout 55P03", err)
	}
	if took < window || took > window+5*time.Second {
		t.Errorf("the boot's ensure returned after %s, want about its window %s", took, window)
	}
	if textTreePartitionOf(t, database, version) {
		t.Errorf("text_trees has a partition of version %d although the lock outlasted the boot's window", version)
	}
}

// textTreePartitionKey is store's textTreePartitionLockKey ("TTREPART"), the advisory key that
// serializes the partition ensures and repairs. Were the two to differ, the test below would find
// the boot repairing at once, before the holder lets go, and fail.
const textTreePartitionKey int64 = 0x5454524550415254

// leaveTextTreePartitionPending starts a concurrent detach of the partition name and ends it while
// it waits for a transaction that holds a lock on text_trees, after its first step committed: the
// partition is left pending, as a newer build's retention leaves it when its detach is cut short.
func leaveTextTreePartitionPending(t *testing.T, database *store.Store, name string) {
	t.Helper()
	ctx := context.Background()
	connect := func() *pgx.Conn {
		t.Helper()
		conn, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close(context.Background()) })
		return conn
	}
	holder, detacher := connect(), connect()
	held, err := holder.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := held.Exec(ctx, `select from public.text_trees limit 0`); err != nil {
		t.Fatalf("hold a lock on text_trees: %v", err)
	}
	if _, err := detacher.Exec(ctx, `set statement_timeout = '1s'`); err != nil {
		t.Fatal(err)
	}
	if _, err := detacher.Exec(ctx, `alter table public.text_trees detach partition `+pgx.Identifier{"public", name}.Sanitize()+` concurrently`); err == nil {
		t.Fatalf("the detach of %s beside a holder of text_trees finished, want it cut short by its statement timeout", name)
	}
	if err := held.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	partitions, err := store.TextTreePartitions(ctx, database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range partitions {
		if p.Name == name && p.DetachPending {
			return
		}
	}
	t.Fatalf("control: %s is not pending after the interrupted detach: %+v", name, partitions)
}

// A boot whose version only a detach-pending partition covers, while another process holds the
// partition key for its own repair, does not give up: it tries again until the key is free - here a
// second and a half into its window - and then repairs the partition itself. The boot's ensure runs
// on a goroutine of its own; the key's holder stays on the test goroutine.
func TestTheBootRepairsAPendingPartitionOnceAnotherProcessLetsGoOfTheKey(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	version := pmdoc.DisplayTreeVersionNow()
	if err := store.EnsureTextTreePartition(ctx, database.Pool, version); err != nil {
		t.Fatalf("make the partition of version %d: %v", version, err)
	}
	leaveTextTreePartitionPending(t, database, fmt.Sprintf("text_trees_v%d", version))
	holder, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = holder.Close(context.Background()) })
	if _, err := holder.Exec(ctx, `select pg_advisory_lock($1)`, textTreePartitionKey); err != nil {
		t.Fatalf("hold the partition key: %v", err)
	}
	const held = 1500 * time.Millisecond

	type ensureResult struct {
		err  error
		took time.Duration
	}
	result := make(chan ensureResult, 1)
	began := time.Now()
	go func() {
		err := ensureTextTreePartitionAtBoot(context.Background(), database.Pool, version, textTreePartitionBootWindow)
		result <- ensureResult{err, time.Since(began)}
	}()
	time.Sleep(held)
	if _, err := holder.Exec(ctx, `select pg_advisory_unlock($1)`, textTreePartitionKey); err != nil {
		t.Errorf("let go of the partition key: %v", err)
	}
	ensured := <-result
	if ensured.err != nil {
		t.Fatalf("the boot's ensure beside a holder of the partition key answered %v, want it to repair the partition once the key is free", ensured.err)
	}
	if ensured.took < held {
		t.Errorf("the boot's ensure returned after %s, before the key was free at %s", ensured.took, held)
	}
	if !textTreePartitionOf(t, database, version) {
		t.Errorf("text_trees has no attached partition of version %d after the boot's ensure", version)
	}
}

// A process boots over a database whose text_trees holds no partition of its version and makes
// it before it serves, with the display tree fill off, so nothing but the boot makes it.
func TestABootedProcessHasMadeThePartitionOfItsVersion(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	version := pmdoc.DisplayTreeVersionNow()
	if textTreePartitionOf(t, database, version) {
		t.Fatalf("control: a fresh database already holds the partition of version %d", version)
	}
	process := startDispatchProcessWith(t, databaseURLOf(t, database), dispatchOptions{Env: map[string]string{"DISPATCH_TEXT_TREE_FILL": "off"}})
	process.waitHealthy(t)
	if !textTreePartitionOf(t, database, version) {
		t.Errorf("text_trees has no partition of version %d once the process serves:\n%s", version, process.Output.String())
	}
}

// A process of this build boots over the state a revert of INFRA-9244 leaves: text_trees a plain
// table while schema_migrations records the three partitioning migrations, so its migrations run
// nothing. It refuses to start, naming the state and the delete that lets a boot partition the table
// again, and leaves the table as it is, rather than serve a table no partition ensure can attach to.
func TestABootOverTheTextTreesARevertLeftPlainRefusesToStart(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(ctx, `drop table public.text_trees`); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `create table public.text_trees (
		sum bytea not null, mode smallint not null, version integer not null, tree bytea not null,
		created_at timestamptz not null default now(), primary key (sum, mode, version))`); err != nil {
		t.Fatal(err)
	}
	process := startDispatchProcessWith(t, databaseURLOf(t, database), dispatchOptions{Env: map[string]string{"DISPATCH_TEXT_TREE_FILL": "off"}})
	process.WaitExit(t, "booting over a text_trees a revert left plain")
	if code := process.Cmd.ProcessState.ExitCode(); code == 0 {
		t.Errorf("the process exited 0, want a refusal:\n%s", process.Output.String())
	}
	if !process.logged(store.TextTreesRollbackVersionsDelete) {
		t.Errorf("the process's output does not name %q:\n%s", store.TextTreesRollbackVersionsDelete, process.Output.String())
	}
	var kind string
	if err := database.Pool.QueryRow(ctx, `select relkind::text from pg_class where oid = 'public.text_trees'::regclass`).Scan(&kind); err != nil {
		t.Fatal(err)
	}
	if kind != "r" {
		t.Errorf("text_trees is of kind %q after the refused boot, want the plain table r", kind)
	}
}
