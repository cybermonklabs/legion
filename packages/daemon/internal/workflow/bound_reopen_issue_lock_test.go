package workflow

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestABoundReopenOfAnUnrecordedIssueWaitsForItsIssueLock: a labelled, bound member with no record rejoins its
// parent's live tree (plan J-b). A native launch of that issue finds no row either, so both take
// store.LockNativeTaskIssue and read the issue again. PlanBoundReopen takes the lock before that read, so it waits for a
// holder and then sees what the holder committed. The holder here writes the issue's row under the lock; the join then
// waits instead of placing the issue.
func TestABoundReopenOfAnUnrecordedIssueWaitsForItsIssueLock(t *testing.T) {
	t.Parallel()
	const member, root = "LEGION-210", "LEGION-208"
	fact := intake.DispatchIssue{Key: member, Seq: 4, Type: "issue.updated", Status: "in_progress", Title: "member", Parent: root, Rank: "V",
		ResolvedRepo: "sjawhar/legion", HandedOver: true, TaskBoundKnown: true, TaskBound: true, AncestorReopenSeq: 4}
	type planned struct {
		join *BoundReopen
		err  error
	}
	// plan runs PlanBoundReopen in its own fact transaction under a held tree lock, as admission does, and sends the
	// transaction's backend before it plans. It rolls back: the test reads the decision, not a write.
	plan := func(t *testing.T, pool *pgxpool.Pool) (backend int32, ended chan planned) {
		t.Helper()
		pids, ended := make(chan int32, 1), make(chan planned, 1)
		ctx := testpg.Held(t, pg.InClass(t.Context(), pg.ClassFacts))
		go func() {
			var out planned
			defer func() { ended <- out }()
			tx, err := testpg.ForProject(pool).BeginTx(ctx, pgx.TxOptions{})
			if err != nil {
				out.err = err
				close(pids)
				return
			}
			defer tx.Rollback(context.WithoutCancel(ctx))
			var pid int32
			if out.err = tx.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); out.err != nil {
				close(pids)
				return
			}
			pids <- pid
			out.join, out.err = testEngine(config.DesignGateRootIssues, nil).PlanBoundReopen(ctx, tx, nil, fact)
		}()
		backend, began := <-pids
		if !began {
			t.Fatalf("begin the join's transaction: %v", testwait.Receive(t, "the join's transaction to end", ended).err)
		}
		return backend, ended
	}
	// holder takes the issue's lock, as a native launch that found no row does, and, when row is set, writes the
	// issue's row under it. It holds its transaction open until release, then commits.
	holder := func(t *testing.T, pool *pgxpool.Pool, row bool) (backend int32, release func() error) {
		t.Helper()
		tx, err := pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) })
		if err := tx.QueryRow(t.Context(), `select pg_backend_pid()`).Scan(&backend); err != nil {
			t.Fatal(err)
		}
		if err := store.LockNativeTaskIssue(t.Context(), tx, member); err != nil {
			t.Fatalf("take the issue lock of %s: %v", member, err)
		}
		if row {
			parent := root
			if err := recordtest.WriteIssue(t.Context(), tx, record.NewStore(), record.Issue{Key: member, Repo: "sjawhar/legion", DefaultBranch: "main",
				GitHubRepo: "sjawhar/legion", Tree: root, Parent: &parent, Project: "LEGION", Title: "member", Phase: phase.Planning, Generation: 1,
				Status: "in_progress", Rank: "V", HandedOver: true}); err != nil {
				t.Fatalf("write the row of %s under its issue lock: %v", member, err)
			}
		}
		return backend, func() error { return tx.Commit(t.Context()) }
	}
	// waits fails the test when the join ends before it is seen waiting on the holder's backend.
	waits := func(t *testing.T, pool *pgxpool.Pool, waiter, holding int32, ended chan planned) {
		t.Helper()
		testwait.Eventually(t, "the join to wait for the issue lock", func() bool {
			select {
			case out := <-ended:
				t.Fatalf("the join ended (%+v, %v) before it was seen waiting on backend %d, which holds the issue lock of %s", out.join, out.err, holding, member)
			default:
			}
			var blocked bool
			if err := pool.QueryRow(context.Background(), `select $2 = any(pg_blocking_pids($1))`, waiter, holding).Scan(&blocked); err != nil {
				t.Fatal(err)
			}
			return blocked
		})
	}
	// placed fails the test unless the plan is a placement with no wait: the production path past the lock.
	placed := func(t *testing.T, out planned) {
		t.Helper()
		if out.err != nil || out.join == nil || out.join.Waiting != "" {
			t.Fatalf("plan the join of unrecorded %s = %+v, %v; want a placement in %s's tree with no wait", member, out.join, out.err, root)
		}
	}

	t.Run("with no launch in flight the join of an unrecorded issue is placed", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		openTree(t, pool)
		_, ended := plan(t, pool)
		placed(t, testwait.Receive(t, "the join to be planned", ended))
	})

	t.Run("a join waits for the issue lock and sees the row its holder wrote", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		openTree(t, pool)
		holding, release := holder(t, pool, true)
		waiter, ended := plan(t, pool)
		waits(t, pool, waiter, holding, ended)
		if err := release(); err != nil {
			t.Fatalf("commit the row of %s: %v", member, err)
		}
		out := testwait.Receive(t, "the join to be planned", ended)
		const want = "the issue gained a record during admission"
		if out.err != nil || out.join == nil || out.join.Waiting != want {
			t.Fatalf("plan the join of %s after a row was committed under its issue lock = %+v, %v; want it waiting with %q",
				member, out.join, out.err, want)
		}
	})

	t.Run("a join that waited for a holder that wrote no row is placed", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		openTree(t, pool)
		holding, release := holder(t, pool, false)
		waiter, ended := plan(t, pool)
		waits(t, pool, waiter, holding, ended)
		if err := release(); err != nil {
			t.Fatalf("commit the issue lock's holder: %v", err)
		}
		placed(t, testwait.Receive(t, "the join to be planned", ended))
	})
}

// TestABoundIssueWaitsForAParentTreeThatIsNotLiveUnlessItIsAnUnrecordedTodoUnderADoneRoot: a bound parent whose tree
// is not live holds the join unless nothing can make that tree live for the issue. In the matrix's M4 boundroot
// cells the root is closed (phase done) and lingers while Dispatch shows it in_progress: its binding leaves the
// project, so no parent-status reopen readmits it. An unrecorded todo with no ancestor reopen under that root has
// nothing to wait for: PlanBoundReopen returns no plan, and admission takes the todo as the main branch does. Under
// the same root an unrecorded issue with an ancestor reopen, and a recorded member, still wait. So does an
// unrecorded todo under a running root whose tree lifecycle the operator holds: that tree can be live again.
func TestABoundIssueWaitsForAParentTreeThatIsNotLiveUnlessItIsAnUnrecordedTodoUnderADoneRoot(t *testing.T) {
	t.Parallel()
	const root, child = "LEGION-208", "LEGION-209"
	const notLive = "the bound parent's tree is not live"
	rootIssue := func(at phase.Phase) record.Issue {
		return record.Issue{Key: root, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: root,
			Project: "LEGION", Title: "root", Phase: at, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress",
			Rank: "U", HandedOver: true, LastDispatchSeq: 5}
	}
	// doneRoot is the boundroot state: a closed root that lingers. seedIssue would store a new row at admitted
	// whatever Phase says, so seedAt stands it at done.
	doneRoot := func(t *testing.T) *pgxpool.Pool {
		t.Helper()
		pool := migratedPool(t)
		closed := rootIssue(phase.Done)
		closed.LingerUntil = new(time.Now().Add(time.Hour))
		seedAt(t, pool, closed, phase.Done)
		return pool
	}
	// heldRoot is a running root whose tree lifecycle the operator holds: the lifecycle is not under workflow
	// authority and the root is not a queued root, so its tree is not live until the operator hands it back.
	heldRoot := func(t *testing.T) *pgxpool.Pool {
		t.Helper()
		pool := migratedPool(t)
		seedAt(t, pool, rootIssue(phase.Planning), phase.Planning)
		seedOperatorTree(t, pool, root)
		return pool
	}
	// plan runs PlanBoundReopen in a fact transaction under a held tree lock, as admission does, and rolls back. In
	// that transaction it first checks that the root stands at the phase the case names with a tree that is not
	// live, and that no return of PlanBoundReopen before the live-tree test applies to the case.
	plan := func(t *testing.T, pool *pgxpool.Pool, at phase.Phase, operator bool, recorded *record.Issue,
		fact intake.DispatchIssue,
	) (*BoundReopen, error) {
		t.Helper()
		ctx := testpg.Held(t, pg.InClass(t.Context(), pg.ClassFacts))
		tx, err := testpg.ForProject(pool).BeginTx(ctx, pgx.TxOptions{})
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(context.WithoutCancel(ctx))
		records, steps := record.NewStore(), config.DesignGateRootIssues.Steps()
		stored, err := records.Issue(ctx, tx, root)
		if err != nil || stored == nil {
			t.Fatalf("SETUP: read %s: %+v, %v", root, stored, err)
		}
		lifecycle, _, err := record.RootFacts(ctx, records, tx, *stored, steps)
		if err != nil {
			t.Fatalf("SETUP: read the tree facts of %s: %v", root, err)
		}
		live, err := record.TreeLive(ctx, records, tx, *stored, steps)
		if err != nil || live || stored.Phase != at || stored.Tree != root || stored.StoppedBy != "" ||
			record.OutOfWorkflow(stored.Status) || lifecycle.HeldByOperator() != operator {
			t.Fatalf("SETUP: %s must stand at %s as its own tree, in workflow and unstopped, with a tree that is not live and an operator hold %t: "+
				"live=%t phase=%s tree=%s status=%s stopped=%q operator=%t, %v",
				root, at, operator, live, stored.Phase, stored.Tree, stored.Status, stored.StoppedBy, lifecycle.HeldByOperator(), err)
		}
		if !fact.UnderParentOfItsProject() || fact.Parent != root || !fact.TaskBoundKnown || !fact.TaskBound ||
			fact.Status != "todo" && (!fact.HasAncestorReopen() || !fact.HandedOver) {
			t.Fatalf("SETUP: the fact must be bound under %s and reach the plan: %+v", root, fact)
		}
		if recorded != nil {
			_, proven := fact.ReadmissionSeq()
			if !recorded.Behind(fact.Seq) || recorded.Key == recorded.Tree || recorded.Phase != phase.Done || recorded.Tree == root ||
				!fact.HasAncestorReopen() && !proven {
				t.Fatalf("SETUP: the member must be a finished member of another tree that a proven move passes: %+v, %+v", recorded, fact)
			}
		}
		return testEngine(config.DesignGateRootIssues, nil).PlanBoundReopen(ctx, tx, recorded, fact)
	}
	unreopenedTodo := func(t *testing.T) intake.DispatchIssue {
		t.Helper()
		fact := childTodo(6, "sjawhar/legion")
		fact.HandedOver, fact.TaskBoundKnown, fact.TaskBound = true, true, true
		if fact.HasAncestorReopen() || len(fact.ReopenedAncestors) != 0 {
			t.Fatalf("SETUP: the bound todo must carry no ancestor reopen: %+v", fact)
		}
		return fact
	}

	t.Run("an unrecorded todo with no reopen under a done root whose tree is not live is not planned", func(t *testing.T) {
		t.Parallel()
		join, err := plan(t, doneRoot(t), phase.Done, false, nil, unreopenedTodo(t))
		if err != nil || join != nil {
			t.Fatalf("plan unrecorded %s under done %s = %+v, %v; want no plan, so admission takes the todo as the main branch does",
				child, root, join, err)
		}
	})

	t.Run("an unrecorded issue with a reopen under a done root whose tree is not live waits", func(t *testing.T) {
		t.Parallel()
		fact := intake.DispatchIssue{Key: child, Seq: 6, Type: "issue.updated", Status: "in_progress", Title: "child", Parent: root, Rank: "V",
			ResolvedRepo: "sjawhar/legion", HandedOver: true, TaskBoundKnown: true, TaskBound: true, AncestorReopenSeq: 6}
		if !fact.HasAncestorReopen() {
			t.Fatalf("SETUP: the fact must carry an ancestor reopen: %+v", fact)
		}
		join, err := plan(t, doneRoot(t), phase.Done, false, nil, fact)
		if err != nil || join == nil || join.Waiting != notLive {
			t.Fatalf("plan reopened unrecorded %s under done %s = %+v, %v; want it waiting with %q", child, root, join, err, notLive)
		}
	})

	t.Run("a recorded member under a done root whose tree is not live waits", func(t *testing.T) {
		t.Parallel()
		const formerTree = "LEGION-207"
		parent := root
		// PlanBoundReopen reads only this record of the member before the live-tree test, so the member needs no row.
		member := record.Issue{Key: child, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: formerTree,
			Parent: &parent, Project: "LEGION", Title: "child", Phase: phase.Done, Generation: 1, Status: record.DoneStatus,
			DispatchStatus: record.DoneStatus, Rank: "V", HandedOver: true, LastDispatchSeq: 2}
		fact := unreopenedTodo(t)
		fact.TodoMoveSeq = fact.Seq
		join, err := plan(t, doneRoot(t), phase.Done, false, &member, fact)
		if err != nil || join == nil || join.Waiting != notLive {
			t.Fatalf("plan recorded member %s of %s under done %s = %+v, %v; want it waiting with %q", child, formerTree, root, join, err, notLive)
		}
	})

	t.Run("an unrecorded todo with no reopen under a running root the operator holds waits", func(t *testing.T) {
		t.Parallel()
		join, err := plan(t, heldRoot(t), phase.Planning, true, nil, unreopenedTodo(t))
		if err != nil || join == nil || join.Waiting != notLive {
			t.Fatalf("plan unrecorded %s under %s held by the operator = %+v, %v; want it waiting with %q", child, root, join, err, notLive)
		}
	})
}
