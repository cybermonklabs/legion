package admit

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelifecycle"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelock"
	"github.com/cybermonklabs/legion/packages/envoy/lockwaittest"
)

type leavingPass struct {
	record.Store
	issue string
	leave int
}

func (p *leavingPass) LockCurrentIssue(ctx context.Context, tx pgx.Tx, copied record.Issue) (bool, error) {
	if copied.Key == p.issue && p.leave > 0 {
		p.leave--
		return false, nil
	}
	return p.Store.LockCurrentIssue(ctx, tx, copied)
}

func TestAPassThatLeavesAnIssueOwesTheNextPass(t *testing.T) {
	t.Parallel()
	const (
		stands  = "LEGION-168"
		tree    = "LEGION-200"
		blocker = "LEGION-90"
	)
	holds := func(want bool) func(*testing.T, *pgxpool.Pool, string) bool {
		return func(t *testing.T, pool *pgxpool.Pool, key string) bool { return holdsSlot(t, pool, key) == want }
	}
	for _, c := range []struct {
		name  string
		issue string
		seed  func(*testing.T, *pgxpool.Pool)
		pass  func(*testing.T, *pgxpool.Pool, *Admission)
		done  func(*testing.T, *pgxpool.Pool, string) bool
	}{
		{
			name: "a queued root that a slot is free for", issue: stands, done: holds(true),
			seed: func(t *testing.T, pool *pgxpool.Pool) { putIssue(t, pool, queuedRoot(stands, "", "A", 1)) },
		},
		{
			name: "an answered root", issue: "LEGION-100",
			seed: func(t *testing.T, pool *pgxpool.Pool) {
				awaitingRoot(t, pool, record.Awaiting{Ask: "ask-old", Since: seqMark(10), AnsweredAt: new(fixedNow), AnsweredBy: record.AnsweredByAsk, AnsweredDetail: "ask-old"})
			},
			done: func(t *testing.T, pool *pgxpool.Pool, key string) bool { return issue(t, pool, key).Awaiting == nil },
		},
		{
			name: "a child that waits for its first phase", issue: "LEGION-201", done: holds(true),
			seed: func(t *testing.T, pool *pgxpool.Pool) {
				p0Tree(t, pool, tree, "B", record.P1, true)
				matrixMember(t, pool, tree, "LEGION-201", "B1", phase.Admitted, "todo", func(member *record.Issue) { member.HandedOver = true })
			},
		},
		{
			name: "a slot in a phase that keeps none", issue: stands, done: holds(false),
			seed: func(t *testing.T, pool *pgxpool.Pool) {
				seedSlottedInPhase(t, pool, testProject, stands, "A", phase.Accepting, nil)
			},
		},
		{
			name: "a slot of an issue that waits for another one", issue: stands, done: holds(false),
			seed: func(t *testing.T, pool *pgxpool.Pool) {
				seedStarted(t, pool, stands, phase.Implementing, nil)
				seedMirror(t, pool, stands, "in_progress", blocker)
				seedMirror(t, pool, blocker, "in_progress")
			},
		},
		{
			name: "the mark of a slot given back for a wait, in a phase that keeps none", issue: stands,
			seed: func(t *testing.T, pool *pgxpool.Pool) {
				seedSlottedInPhase(t, pool, testProject, stands, "A", phase.Accepting, nil)
				inTx(t, pool, func(tx pgx.Tx) {
					if err := record.NewStore().ReleaseSlotForWait(context.Background(), tx, stands, fixedNow); err != nil {
						t.Fatalf("release the slot of %s for a wait: %v", stands, err)
					}
				})
			},
			done: func(t *testing.T, pool *pgxpool.Pool, key string) bool {
				return issue(t, pool, key).ReleasedForWaitAt == nil
			},
		},
		{
			name: "a slot owed to an approved issue", issue: stands,
			seed: func(t *testing.T, pool *pgxpool.Pool) {
				standing := queuedRoot(stands, "", "A", 1)
				standing.Phase, standing.Status, standing.DispatchStatus = phase.Implementing, "in_progress", "in_progress"
				putIssue(t, pool, standing)
				seedLifecycle(t, pool, stands)
				inTx(t, pool, func(tx pgx.Tx) {
					if err := record.NewStore().BindSlot(context.Background(), tx, stands, record.SlotBinding{Tree: stands, Generation: 1,
						Task: "default", PullRequest: 42, ReviewEntry: 1, Head: "head-1", ApprovedAt: fixedNow.Add(-time.Hour), Owed: true}); err != nil {
						t.Fatalf("owe %s its slot: %v", stands, err)
					}
				})
			},
			done: func(t *testing.T, pool *pgxpool.Pool, key string) bool {
				return holdsSlot(t, pool, key) && !issue(t, pool, key).SlotBinding.Owed
			},
		},
		{
			name: "a queued root that joins the tree of its parent", issue: stands,
			seed: func(t *testing.T, pool *pgxpool.Pool) {
				seedOpenTree(t, pool, tree)
				putIssue(t, pool, queuedRoot(stands, tree, "B", 1))
			},
			pass: func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
				if _, err := intake.ApplyFact(context.Background(), testpg.ForProject(pool), "controller", "tick", intake.ControllerTick{}, admission); err != nil {
					t.Fatalf("apply the tick: %v", err)
				}
			},
			done: func(t *testing.T, pool *pgxpool.Pool, key string) bool { return issue(t, pool, key).Tree == tree },
		},
		{
			name: "a quiet tree that the controller hears of", issue: stands,
			seed: func(t *testing.T, pool *pgxpool.Pool) {
				registerController(t, pool)
				seedSlottedInPhase(t, pool, testProject, stands, "A", phase.Implementing, nil)
			},
			pass: func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
				admission.now = func() time.Time { return time.Now().Add(7 * time.Hour) }
				runPass(t, pool, admission, aTick)
			},
			done: func(t *testing.T, pool *pgxpool.Pool, key string) bool {
				var told int
				if err := pool.QueryRow(t.Context(), `select count(*) from outbox where kind = 'controller_notice'
					and payload->>'kind' = 'tree-stalled' and issue = $1`, key).Scan(&told); err != nil {
					t.Fatalf("read the notices of %s: %v", key, err)
				}
				return told == 1
			},
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			for _, leaves := range []bool{false, true} {
				pool := migratedPool(t)
				seedNoRankRoute(t, pool)
				c.seed(t, pool)
				admission := newAdmissionWithGate(t, 3, config.DesignGateRootIssues, slog.New(slog.NewTextHandler(io.Discard, nil)))
				beside := &leavingPass{Store: admission.store, issue: c.issue}
				if leaves {
					beside.leave = 1
				}
				admission.store = beside
				if c.pass != nil {
					c.pass(t, pool, admission)
				} else {
					runPass(t, pool, admission, aTick)
				}
				if beside.leave != 0 {
					t.Fatalf("the pass locked no row of %s", c.issue)
				}
				if owed, paid, _ := admission.OwedPasses(); (owed > paid) != leaves {
					t.Errorf("a pass that left the issue: %t; it owes %d passes and %d are paid, want one owed only when it left the issue", leaves, owed, paid)
				}
				settleOwedPasses(t, pool, admission)
				if !c.done(t, pool, c.issue) {
					t.Errorf("a pass that left the issue: %t; after the owed passes %s stands at %+v", leaves, c.issue, issue(t, pool, c.issue))
				}
			}
		})
	}
}

func TestAPassThatLeavesAGrantedRootOwesTheNextPass(t *testing.T) {
	t.Parallel()
	const root = "LEGION-168"
	pool := migratedPool(t)
	seedNoRankRoute(t, pool)
	putIssue(t, pool, queuedRoot(root, "", "A", 1))
	admission := newAdmissionWithGate(t, 3, config.DesignGateRootIssues, slog.New(slog.NewTextHandler(io.Discard, nil)))
	admission.store = &leavingPass{Store: admission.store, issue: root, leave: 1}
	admission.UseTaskAdmission(func(_ context.Context, key string) (dispatch.WorkflowSnapshot, error) {
		return dispatch.WorkflowSnapshot{Issue: key, Project: testProject, Revision: 1, Open: true, Labeled: true, Status: "todo",
			Admission: dispatch.WorkflowAdmission{Eligible: true}}, nil
	}, func(string) {})
	admission.UseTaskGrantFence(func(context.Context, record.SlotReservation) (int64, error) { return 2, nil })
	read := admission.ReadTaskAdmission(t.Context(), []string{root})
	for _, want := range []int{0, 1} {
		if err := store.TransactAdmission(read, testpg.ForProject(pool), func(ctx context.Context, tx pgx.Tx) error {
			return aTick(ctx, tx, admission)
		}); err != nil {
			t.Fatalf("the pass of admission: %v", err)
		}
		reserved, err := store.ReadOnly(t.Context(), pool, "read the reserved slots", record.NewStore().SlotReservations)
		if err != nil {
			t.Fatal(err)
		}
		if owed, paid, _ := admission.OwedPasses(); len(reserved) != want || owed <= paid {
			t.Fatalf("reserved slots %+v, %d passes owed and %d paid; want %d slots and a pass owed", reserved, owed, paid, want)
		}
	}
}

type besideAnOpening struct {
	record.Store
	stop func()
}

func (b *besideAnOpening) OpenTreeLifecycle(ctx context.Context, tx pgx.Tx, project, tree string, authority treelifecycle.Authority) (treelifecycle.Lifecycle, error) {
	if stop := b.stop; stop != nil {
		b.stop = nil
		stop()
	}
	return b.Store.OpenTreeLifecycle(ctx, tx, project, tree, authority)
}

// The mark of a stop alone raises no version of the row, so the pass reads the mark after it locked the row.
func TestAPassLeavesAQueuedRootThatAStopMarksAfterItsRead(t *testing.T) {
	t.Parallel()
	const root = "LEGION-168"
	pool := migratedPool(t)
	seedNoRankRoute(t, pool)
	putIssue(t, pool, queuedRoot(root, "", "A", 1))
	admission := newAdmissionWithGate(t, 3, config.DesignGateRootIssues, slog.New(slog.NewTextHandler(io.Discard, nil)))
	beside := &besideAnOpening{Store: admission.store, stop: func() {
		inTx(t, pool, func(tx pgx.Tx) {
			if marked, err := record.NewStore().MarkStopped(context.Background(), tx, []string{root}, "OTHER-1"); err != nil || len(marked) != 1 {
				t.Fatalf("mark %s stopped: %v, %v", root, marked, err)
			}
		})
	}}
	admission.store = beside
	runPass(t, pool, admission, aTick)
	if beside.stop != nil {
		t.Fatalf("the pass opened no tree of %s", root)
	}
	settleOwedPasses(t, pool, admission)
	var trees int
	if err := pool.QueryRow(t.Context(), `select count(*) from tree_lifecycles where tree = $1`, root).Scan(&trees); err != nil {
		t.Fatal(err)
	}
	if stands := issue(t, pool, root); holdsSlot(t, pool, root) || trees != 0 || stands.Status != "todo" || stands.StoppedBy != "OTHER-1" {
		t.Fatalf("after the stop %s holds a slot: %t, has %d trees and stands at %+v; want no slot, no tree and the stop", root, holdsSlot(t, pool, root), trees, stands)
	}
}

type passAtTheDebt struct{ pass func() }

func (p *passAtTheDebt) Owe(uint64) {
	if pass := p.pass; pass != nil {
		p.pass = nil
		pass()
	}
}

func (*passAtTheDebt) Passed(PassReport) {}

func TestAPassThatBeginsAsASettlementTellsItsDebtPaysForNoAdoption(t *testing.T) {
	t.Parallel()
	const root, tree = "LEGION-168", "LEGION-200"
	pool := migratedPool(t)
	seedNoRankRoute(t, pool)
	seedOpenTree(t, pool, tree)
	putIssue(t, pool, queuedRoot(root, tree, "B", 1))
	admission := newAdmissionWithGate(t, 3, config.DesignGateRootIssues, slog.New(slog.NewTextHandler(io.Discard, nil)))
	admission.store = &leavingPass{Store: admission.store, issue: root, leave: 1}
	beside := &passAtTheDebt{pass: func() { runPass(t, pool, admission, aTick) }}
	admission.UseOwedPassTimer(beside)
	if err := store.TransactScoped(context.Background(), testpg.ForProject(pool), "settle the retained trees", treelock.Exclusive(), admission.ReconcileRetainedTrees); err != nil {
		t.Fatalf("settle the retained trees: %v", err)
	}
	owed, paid, last := admission.OwedPasses()
	if beside.pass != nil || last.Began.IsZero() {
		t.Fatal("no pass ran as the settlement told its debt")
	}
	if owed <= paid || issue(t, pool, root).Tree != root {
		t.Fatalf("%d passes owed and %d paid with %+v, want the root left and a pass owed", owed, paid, issue(t, pool, root))
	}
}

// A paused project adopts nothing. Its resume settles the trees again, so nothing stays owed for the pause.
func TestASettlementOfAPausedProjectOwesNoAdoption(t *testing.T) {
	t.Parallel()
	const root, tree = "LEGION-168", "LEGION-200"
	pool := migratedPool(t)
	seedNoRankRoute(t, pool)
	seedOpenTree(t, pool, tree)
	putIssue(t, pool, queuedRoot(root, tree, "B", 1))
	admission := newAdmissionWithGate(t, 3, config.DesignGateRootIssues, slog.New(slog.NewTextHandler(io.Discard, nil)))
	admission.store = &leavingPass{Store: admission.store, issue: root, leave: 1}
	settle := func() {
		if err := store.TransactScoped(context.Background(), testpg.ForProject(pool), "settle the retained trees", treelock.Exclusive(), admission.ReconcileRetainedTrees); err != nil {
			t.Fatalf("settle the retained trees: %v", err)
		}
		runPass(t, pool, admission, aTick)
	}
	for _, paused := range []bool{false, true} {
		if paused {
			pauseTestProject(t, pool, fixedNow)
		}
		settle()
		if owed, paid, _ := admission.OwedPasses(); (owed > paid) == paused || issue(t, pool, root).Tree != root {
			t.Fatalf("paused %t: %d passes owed and %d paid with %+v; want the root left, and a pass owed only before the pause", paused, owed, paid, issue(t, pool, root))
		}
	}
}

func TestAPassThatOpensATreeWaitsForNoRowThatAFactHolds(t *testing.T) {
	t.Parallel()
	const root = "LEGION-168"
	pool := migratedPool(t)
	seedNoRankRoute(t, pool)
	putIssue(t, pool, queuedRoot(root, "", "A", 1))
	admission := newAdmissionWithGate(t, 3, config.DesignGateRootIssues, slog.New(slog.NewTextHandler(io.Discard, nil)))
	admission.UseExperiments(declaring(config.ExperimentOn))
	fact, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer fact.Rollback(context.Background())
	if err := record.NewStore().KeepIssue(t.Context(), fact, issue(t, pool, root)); err != nil {
		t.Fatalf("hold %s as a fact does: %v", root, err)
	}
	ended := make(chan struct{})
	go func() { defer close(ended); runPass(t, pool, admission, aTick) }()
	waits := false
	testwait.Eventually(t, "the pass to end or to wait for the fact", func() bool {
		select {
		case <-ended:
			return true
		default:
		}
		var waiting int
		waits = pool.QueryRow(t.Context(), lockwaittest.CountWaiting).Scan(&waiting) == nil && waiting > 0
		return waits
	})
	if err := fact.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the pass to end", ended)
	if waits {
		t.Error("the pass waited for a row that a fact holds, while it held the lock of admission")
	}
	settleOwedPasses(t, pool, admission)
	if stands := issue(t, pool, root); !holdsSlot(t, pool, root) || memoryOf(t, pool, root) != drawnAs("memory", string(config.ExperimentOn), &fixedNow) {
		t.Errorf("after the fact and the owed passes %s stands at %+v, holds a slot: %t; want it admitted with its experiments drawn", root, stands, holdsSlot(t, pool, root))
	}
}
