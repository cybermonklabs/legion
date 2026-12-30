package admit

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/lockwaittest"
	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

type lateAdmission struct {
	t    testing.TB
	fact intake.Fact
}

func (l *lateAdmission) Apply(_ context.Context, _ pgx.Tx, fact intake.Fact) (intake.Result, error) {
	l.fact = fact
	return intake.Result{}, nil
}

func (*lateAdmission) OpenFact(ctx context.Context) context.Context { return ctx }

func (l *lateAdmission) SettleFact(ctx context.Context, tx pgx.Tx) error {
	if l.fact == nil {
		return nil
	}
	if asks, err := (admissionFirst{record.NewStore()}).asks(ctx, tx, l.fact); err != nil || asks {
		return err
	}
	var before, after int
	const held = "select count(*) from pg_locks where pid = pg_backend_pid() and locktype = 'advisory' and granted"
	if err := tx.QueryRow(ctx, held).Scan(&before); err != nil {
		return err
	}
	if err := pg.TakeLock(ctx, tx, pg.KeyEngine, "admission"); err != nil {
		return err
	}
	if err := tx.QueryRow(ctx, held).Scan(&after); err != nil {
		return err
	}
	if before == after {
		l.t.Errorf("the fact %T took the lock of admission after its first write: asksAdmission has to name it", l.fact)
	}
	return nil
}

// A pass holds the lock of admission alone. Each case has it write its rows once the other transaction waits, so the two
// wait for each other where that transaction holds one of those rows by then.
func TestAFactAndAPassOfAdmissionDoNotWaitForEachOther(t *testing.T) {
	t.Parallel()
	const tree, child, ask = "LEGION-168", "LEGION-214", "dispatch://LEGION-168/ask/ask-1"
	moved := intake.DispatchIssue{Key: child, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "todo", Title: child, Parent: tree,
		Rank: "B", HandedOver: handed}
	issueFact := func(pool *pgxpool.Pool, admission *Admission) <-chan error {
		return applying(pool, "dispatch", "moved", moved, Handlers(record.NewStore(), testProject, admission.engine, admission)...)
	}
	admits := func(ctx context.Context, tx pgx.Tx, admission *Admission) error {
		_, err := admission.Apply(ctx, tx, intake.ControllerTick{})
		return err
	}
	for name, tc := range map[string]struct {
		kept  bool
		write func(*pgxpool.Pool, *Admission) <-chan error
		pass  func(context.Context, pgx.Tx, *Admission) error
	}{
		"an issue fact that brings a queued root into a tree, and the pass that admits the tree": {kept: true, write: issueFact, pass: admits},
		"the retained listing that brings a queued root into a tree, and the pass that admits the tree": {kept: true,
			write: func(pool *pgxpool.Pool, admission *Admission) <-chan error {
				admission.retainedListings = map[string]heldSummary{child: {summary: moved, stamp: 1}}
				ended := make(chan error, 1)
				go func() {
					ended <- store.TransactScoped(context.Background(), testpg.ForProject(pool), "settle the retained trees", treelock.Exclusive(), admission.ReconcileRetainedTrees)
				}()
				return ended
			}, pass: admits},
		"an issue fact, and the pass that copies its issue from a listing, with nothing kept": {write: issueFact,
			pass: func(ctx context.Context, tx pgx.Tx, _ *Admission) error {
				return blockers.Reconcile(ctx, tx, record.NewStore(), testProject, []dispatch.IssueSummary{{Key: child, Status: "todo", Title: child, LastSeq: 1}})
			}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			pool := migratedPool(t)
			admission := quiet(t, 1)
			putIssue(t, pool, queuedRoot(tree, "", "A", 1))
			putIssue(t, pool, queuedRoot(child, "", "B", 1))
			seedNoRankRoute(t, pool)
			if tc.kept {
				keepParkedDecision(t, pool, tree, tree, ask)
			}
			var ended <-chan error
			if err := store.TransactAdmission(ctx, testpg.ForProject(pool), func(ctx context.Context, tx pgx.Tx) error {
				ended = tc.write(pool, admission)
				testwait.Eventually(t, "the other transaction to wait for the pass", func() bool {
					var blocked int
					err := pool.QueryRow(t.Context(), "select count(*) from pg_stat_activity where datname = current_database() and "+lockwaittest.Waiting).Scan(&blocked)
					return err == nil && blocked == 1
				})
				return tc.pass(ctx, tx, admission)
			}); err != nil {
				t.Errorf("the pass ended with %v", err)
			}
			if err := testwait.Receive(t, "the other transaction to end", ended); err != nil {
				t.Errorf("the other transaction ended with %v", err)
			}
			if got := issue(t, pool, child); got.Tree != tree {
				t.Errorf("%s stands in the tree of %s, want %s", child, got.Tree, tree)
			}
			if tc.kept {
				if got := issue(t, pool, tree); got.Status != "in_progress" {
					t.Errorf("%s is %s, want the pass to have admitted it", tree, got.Status)
				}
				if stands, _ := keptOwner(t, pool, ask); stands != tree || timesNamed(namings(t, pool, tree), ask) == 0 {
					t.Errorf("the decision stands under %s and %d messages name it, want it kept for %s and named", stands, timesNamed(namings(t, pool, tree), ask), tree)
				}
			}
		})
	}
}
