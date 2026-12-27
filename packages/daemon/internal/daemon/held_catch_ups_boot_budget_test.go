package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type bootSweepToItsBudget struct {
	*fake.Runtime
	once  sync.Once
	ended chan bootSweepEnded
}

type bootSweepEnded struct {
	began, returned, deadline time.Time
	err                       error
}

func (r *bootSweepToItsBudget) ReconcileOrphans(ctx context.Context, known []runtime.Known, grace time.Duration) error {
	if err := r.Runtime.ReconcileOrphans(ctx, known, grace); err != nil || grace != 0 {
		return err
	}
	r.once.Do(func() {
		began := time.Now()
		deadline, _ := ctx.Deadline()
		<-ctx.Done()
		r.ended <- bootSweepEnded{began: began, returned: time.Now(), deadline: deadline, err: ctx.Err()}
	})
	return nil
}

//nolint:paralleltest // it holds the reconciliation to be given its whole bound less at most 3 s, the real time its boot spends on the steps before the call, which the load of the package's parallel tests could stretch.
func TestABootWhoseOrphanSweepSpendsItsBudgetStillRestoresItsHeldCatchUps(t *testing.T) {
	cfg := workflowConfig(t, workflowNATS(t))
	ctx := context.Background()
	st, err := testpg.OpenStore(ctx, cfg.PostgresDSN)
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	defer st.Close()
	migrateTestStore(t, ctx, cfg.PostgresDSN, st)
	issue := cfg.Project + "-1"
	row := mustOutboxRow(t, issue, record.Notice{Kind: "catch-up", Role: claim.RoleArchitect, Reason: "the tree of " + issue,
		PacedAt: record.CatchUpHeldAt, PacedFrom: time.Now().UTC(), CatchUp: &record.CatchUp{Generation: 1, Launch: 1}}, record.CatchUpHeldAt)
	var id int64
	if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		id, err = record.NewStore().EnqueueID(ctx, tx, row)
		return err
	}); err != nil {
		t.Fatalf("hold a catch-up in the outbox: %v", err)
	}

	rt := &bootSweepToItsBudget{Runtime: fake.NewRuntime(), ended: make(chan bootSweepEnded, 1)}
	o := fakeRuntime(rt, &built{})
	o.workflowTokens = &workflowTokenRecorder{}
	o.holdOutbox = func(row record.OutboxRow) bool { return row.Kind == record.OutboxKindNotice }
	o.bootTimeout = 6 * time.Second
	startDaemonLogging(t, cfg, o, quietLogger())

	select {
	case ended := <-rt.ended:
		bound := o.bootTimeout
		given := ended.deadline.Sub(ended.began)
		if !errors.Is(ended.err, context.DeadlineExceeded) || given > bound || given < bound-3*time.Second ||
			ended.returned.Before(ended.deadline) {
			t.Fatalf("the boot's orphan reconciliation was given %s and returned at %s with %v; want it to wait out its whole bound of %s, until its deadline %s, which is the boot under test",
				given, ended.returned.UTC().Format(time.RFC3339Nano), ended.err, bound, ended.deadline.UTC().Format(time.RFC3339Nano))
		}
	default:
		t.Fatal("the daemon served before its boot's orphan reconciliation ended")
	}
	var nextAt time.Time
	if err := st.Pool().QueryRow(ctx, "select next_at from outbox where id = $1", id).Scan(&nextAt); err != nil {
		t.Fatalf("read the held catch-up's row %d: %v", id, err)
	}
	if record.CatchUpIsHeld(nextAt) {
		t.Fatalf("the catch-up's row %d is still held at %s after the boot; want it restored, which with the pacing off makes it due", id, nextAt)
	}
}

func TestProjectReleaseWaitsForTheInitialRepositoryCachePass(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		entered, finish, stopped := make(chan struct{}), make(chan struct{}), make(chan struct{})
		mark := &projectRelease{}
		enter := sync.OnceFunc(func() { close(entered) })
		rt := &cacheSweepingRuntime{Runtime: fake.NewRuntime(), pass: func(ctx context.Context) error {
			enter()
			select {
			case <-finish:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		}}
		s := &supervision{runtime: rt, plan: plan{orphanSweep: time.Hour, release: mark}, log: quietLogger()}
		go func() {
			defer close(stopped)
			s.reconcileRepositoryCaches(ctx)
		}()
		<-entered
		if !mark.mark() {
			t.Fatal("the first release could not set its mark")
		}
		ready := make(chan error, 1)
		go func() { ready <- mark.awaitSweeps(ctx) }()
		synctest.Wait()
		select {
		case err := <-ready:
			t.Fatalf("release passed the sweeps' turns while the initial repository cache pass was in flight: %v", err)
		default:
		}
		close(finish)
		if err := <-ready; err != nil {
			t.Fatalf("release could not take the sweeps' turns after the initial cache pass ended: %v", err)
		}
		time.Sleep(3 * time.Hour)
		if n := countOf(rt.noted(), cachePass); n != 1 {
			t.Fatalf("%d repository cache passes began, want the one before the release's mark", n)
		}
		cancel()
		<-stopped
	})
}

type cacheSweepingRuntime struct {
	*fake.Runtime
	pass    func(context.Context) error
	orphans func(ctx context.Context, grace time.Duration)
	mu      sync.Mutex
	calls   []string
}

func (r *cacheSweepingRuntime) ReconcileOrphans(ctx context.Context, known []runtime.Known, grace time.Duration) error {
	r.note(fmt.Sprintf("reconcile orphans with grace %s", grace))
	if r.orphans != nil {
		r.orphans(ctx, grace)
	}
	return r.Runtime.ReconcileOrphans(ctx, known, grace)
}

const cachePass = "repository cache pass"

func (r *cacheSweepingRuntime) SweepRepositoryCaches(ctx context.Context) error {
	r.note(cachePass)
	if r.pass != nil {
		return r.pass(ctx)
	}
	return ctx.Err()
}

func (r *cacheSweepingRuntime) note(call string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, call)
}

func (r *cacheSweepingRuntime) noted() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.calls)
}

func countOf(calls []string, call string) int {
	n := 0
	for _, noted := range calls {
		if noted == call {
			n++
		}
	}
	return n
}

func TestAHeldOrphanReconciliationDelaysNoRepositoryCachePass(t *testing.T) {
	t.Parallel()
	held := make(chan struct{})
	var once sync.Once
	rt := &cacheSweepingRuntime{Runtime: fake.NewRuntime()}
	rt.orphans = func(ctx context.Context, grace time.Duration) {
		if grace == 0 {
			return
		}
		once.Do(func() { close(held) })
		<-ctx.Done()
	}
	o := fakeRuntime(rt, &built{})
	o.orphanSweep = 20 * time.Millisecond
	startDaemon(t, testConfig(t), o)
	testwait.Receive(t, "a sweep to wait in its orphan reconciliation", held)
	before := countOf(rt.noted(), cachePass)
	testwait.Eventually(t, "three repository cache passes to begin while the orphan reconciliation waits", func() bool {
		return countOf(rt.noted(), cachePass) >= before+3
	})
	if sweeps := countOf(rt.noted(), fmt.Sprintf("reconcile orphans with grace %s", orphanGrace)); sweeps != 1 {
		t.Fatalf("%d orphan reconciliations began, want the one that waits: the premise of this test", sweeps)
	}
}

//nolint:paralleltest // the second row must observe HTTP readiness and restoration within the cache pass's 5 s wall-clock bound.
func TestTheOrphanSweepPassesOverTheRepositoryCachesBesideTheClaims(t *testing.T) {
	t.Run("the first pass follows the boot's reconciliation, and both recur", func(t *testing.T) {
		rt := &cacheSweepingRuntime{Runtime: fake.NewRuntime()}
		o := fakeRuntime(rt, &built{})
		o.orphanSweep = 20 * time.Millisecond
		startDaemon(t, testConfig(t), o)
		boot := fmt.Sprintf("reconcile orphans with grace %s", time.Duration(0))
		sweep := fmt.Sprintf("reconcile orphans with grace %s", orphanGrace)
		testwait.Eventually(t, "three repository cache passes and two orphan reconciliations", func() bool {
			calls := rt.noted()
			return countOf(calls, cachePass) >= 3 && countOf(calls, sweep) >= 2
		})
		if calls := rt.noted(); calls[0] != boot || countOf(calls, boot) != 1 {
			t.Fatalf("the runtime's calls = %q, want the boot's one reconciliation first", calls)
		}
	})

	t.Run("the boot serves while a cache pass waits out its bound", func(t *testing.T) {
		const interval = 5 * time.Second
		cfg, st := heldCatchUpBoot(t)
		wait := testwait.Context(t)
		var id int64
		var nextAt time.Time
		if err := st.Pool().QueryRow(wait, "select id, next_at from outbox where project = $1 and kind = 'notice'", cfg.Project).Scan(&id, &nextAt); err != nil {
			t.Fatalf("read the catch-up before boot: %v", err)
		}
		if !record.CatchUpIsHeld(nextAt) {
			t.Fatalf("the catch-up's row %d starts at %s, want it held", id, nextAt)
		}

		type cachePassStart struct {
			ctx context.Context
			at  time.Time
		}
		entered := make(chan cachePassStart, 1)
		var first sync.Once
		rt := &cacheSweepingRuntime{Runtime: fake.NewRuntime(), pass: func(ctx context.Context) error {
			first.Do(func() {
				entered <- cachePassStart{ctx: ctx, at: time.Now()}
				select {
				case <-ctx.Done():
				case <-t.Context().Done():
				}
			})
			return ctx.Err()
		}}
		o := heldCatchUpOverrides(rt)
		o.orphanSweep = interval
		logs := &syncBuffer{}
		startDaemonLogging(t, cfg, o, slog.New(slog.NewJSONHandler(logs, nil)))
		var start cachePassStart
		select {
		case start = <-entered:
		case <-time.After(interval):
			t.Fatal("the daemon served, but no repository cache pass began")
		}
		pass := start.ctx
		deadline, ok := pass.Deadline()
		if bound := deadline.Sub(start.at); !ok || bound > interval || bound < interval-time.Second {
			t.Fatalf("the cache pass got %s (deadline set: %t), want one %s sweep interval", bound, ok, interval)
		}
		if err := st.Pool().QueryRow(wait, "select next_at from outbox where id = $1", id).Scan(&nextAt); err != nil {
			t.Fatalf("read the held catch-up's row %d after boot: %v", id, err)
		}
		if record.CatchUpIsHeld(nextAt) {
			t.Fatalf("the catch-up's row %d is still held at %s after boot", id, nextAt)
		}
		if err := pass.Err(); err != nil {
			t.Fatalf("the cache pass ended before readiness and the restored row were observed: %v", err)
		}
		select {
		case <-pass.Done():
			if err := pass.Err(); !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("the cache pass ended with %v, want its deadline", err)
			}
		case <-time.After(2 * interval):
			t.Fatalf("the cache pass did not end within its %s bound", interval)
		}
		const cutShort = "supervise: the repository cache pass ran out of its bound"
		var line string
		if !testwait.Holds(interval, 10*time.Millisecond, func() bool {
			line = logLine(logs.String(), cutShort)
			return line != ""
		}) {
			t.Fatal("no log reported the cut-short cache pass")
		}
		if !strings.Contains(line, `"level":"ERROR"`) || !strings.Contains(line, fmt.Sprintf(`"bound":%d`, interval.Nanoseconds())) ||
			!strings.Contains(line, context.DeadlineExceeded.Error()) {
			t.Fatalf("the cut-short cache pass was logged as %s, want an ERROR naming its %s bound and the deadline", line, interval)
		}
	})
}
