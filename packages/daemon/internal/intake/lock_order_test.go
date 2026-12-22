package intake

import (
	"context"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// A fact that names a pull request takes the project barrier before that pull request's identity
// key (applyFactAttempt: store.TransactScoped's take, then legion_take_pull_request_keys): while an
// exclusive holder holds the barrier, the fact waits on it holding no identity key. The order of
// locks is the pool's fact gate, the barrier, the tree and pull-request keys, then the rows.
func TestAFactWaitingOnTheBarrierHoldsNoIdentityKey(t *testing.T) {
	t.Parallel()
	raw := migratedPool(t)
	pool := testpg.ForProject(raw)
	ctx := context.Background()
	fact := PullRequestSynchronized{Repo: "acme/widgets", Number: 9065, Branch: "legion/LEGION-208", Before: "a", HeadSHA: "b", Sender: "author"}
	if numbers := pullRequestNumbers(fact); len(numbers) != 1 || numbers[0] != 9065 {
		t.Fatalf("the synchronize names the pull requests %v (pullRequestNumbers), want #9065: the case's own premise", numbers)
	}
	holder, err := raw.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	if err := treelock.HoldExclusiveForTests(ctx, holder, testpg.Project); err != nil {
		t.Fatal(err)
	}
	var holderPID int32
	if err := holder.QueryRow(ctx, `select pg_backend_pid()`).Scan(&holderPID); err != nil {
		t.Fatal(err)
	}
	applied := make(chan error, 1)
	go func() {
		_, err := ApplyFact(ctx, pool, "github", "lock-order", fact)
		applied <- err
	}()
	var waiter int32
	if !testwait.Holds(testpg.BarrierWaitBound, testwait.Poll, func() bool {
		// Advisory locks are per database, and the package's other tests wait on barriers of
		// databases of their own: only a waiter in this test's database is the fact.
		err := raw.QueryRow(ctx, `select coalesce(min(pid), 0) from pg_locks
			where locktype = 'advisory' and not granted and classid = 1208004 and objsubid = 2 and pid <> $1
			and database = (select oid from pg_database where datname = current_database())`, holderPID).Scan(&waiter)
		return err == nil && waiter != 0
	}) {
		_ = holder.Rollback(context.Background())
		t.Fatalf("the fact did not wait on the project barrier the test holds (it answered %v)", <-applied)
	}
	var keys int
	if err := raw.QueryRow(ctx, `select count(*) from pg_locks where pid = $1 and locktype = 'advisory' and granted and classid = 1208005`,
		waiter).Scan(&keys); err != nil {
		t.Fatal(err)
	}
	if keys != 0 {
		t.Errorf("while it waited on the project barrier the fact held %d pull-request identity keys (legion_take_pull_request_keys), want none: the barrier comes before the identity keys", keys)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-applied; err != nil {
		t.Fatalf("the fact once the barrier was let go: %v", err)
	}
}
