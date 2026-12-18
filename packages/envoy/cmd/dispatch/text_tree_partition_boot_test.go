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
// ensure's ATTACH waits for it.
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
// that long, and then it makes the partition.
func TestTheBootMakesThisVersionsPartitionOnceALockOnTextTreesEnds(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	version := pmdoc.DisplayTreeVersionNow()
	release := holdTextTreesParent(t, database)
	const held = 1500 * time.Millisecond
	timer := time.AfterFunc(held, release)
	defer timer.Stop()

	began := time.Now()
	err := ensureTextTreePartitionAtBoot(context.Background(), database.Pool, version, textTreePartitionBootWindow)
	took := time.Since(began)
	if err != nil {
		t.Fatalf("the boot's ensure under a lock released after %s answered %v, want it to make the partition", held, err)
	}
	if took < held {
		t.Errorf("the boot's ensure returned after %s, before the lock on text_trees was released at %s", took, held)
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
