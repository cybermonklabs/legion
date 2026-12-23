package admit

// The owed pass's rest after a pass whose commit's outcome the store could not say
// (pg.ErrCommitOutcomeUnknown), measured on a real PostgreSQL: through a proxy that cuts a
// fact's commit (testdb.CommitFaults), and through a commit a deferred trigger holds in progress on
// the server. Such a pass's hooks, admission's report of it among them, wait for the store's answer
// while the fact turn is handed on, so the owed pass applied next takes the fact lock as the bound
// of that pass's end and runs no pass, where it would otherwise run inside that pass's rest.

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// outcomeFactMatch is the SQL every fact's transaction sends (treelock.Take's exclusive barrier,
// legion_take_exclusive), which each fault is armed on.
const outcomeFactMatch = "legion_take_exclusive"

// outcomeRoot is the recorded root whose renames owe the passes of these tests.
const outcomeRoot = "LEGION-101"

// second is the clock's reading n seconds after fixedNow.
func second(n int) time.Time { return fixedNow.Add(time.Duration(n) * time.Second) }

// sharedTurn is the direct pool under the faulted pool's fact gate (store.Pool.FactGate): a fact
// applied on it waits for the gate of a fact applied through the proxy, as two facts of the
// daemon's one pool wait for each other, and reaches the database past the proxy, so it commits
// while the proxy refuses every connection and the first fact's hooks still wait for the store.
type sharedTurn struct {
	*store.Pool
	turns *store.Pool
}

func (p sharedTurn) FactGate(ctx context.Context, exclusive bool) (func(), error) {
	return p.turns.FactGate(ctx, exclusive)
}

// outcomeRig is one cloned database carrying every migration, reached as intake's factFaultRig
// reaches its own: direct, on which the facts that must commit apply, and faulted, the daemon's
// guarded pool (store.Pool) through a proxy whose armed fault cuts one transaction's commit; shared
// is the direct pool under faulted's fact turn. The admission, of one slot, runs on a fake clock
// the test moves, logs as JSON into logs and tells its owed-pass timer, and outcomeRoot waits in
// its line.
type outcomeRig struct {
	direct    *pgxpool.Pool
	faulted   *store.Pool
	shared    sharedTurn
	fault     *testdb.CommitFault
	admission *Admission
	timer     *owedTimer
	clock     *clocktest.Fake
	logs      *testlog.Buffer
}

func newOutcomeRig(t *testing.T) *outcomeRig {
	t.Helper()
	dsn := testpg.Clone(t, "legion_admit_test")
	proxied, fault := testdb.CommitFaults(t, dsn)
	direct := openOutcomePool(t, dsn)
	faulted := testpg.ForProject(openOutcomePool(t, proxied)).(*store.Pool)
	shared := testpg.ForProject(direct).(*store.Pool)
	admission := quiet(t, 1)
	clock := clocktest.New(fixedNow)
	admission.now = clock.Now
	logs := &testlog.Buffer{}
	admission.log = slog.New(slog.NewJSONHandler(logs, nil))
	r := &outcomeRig{direct: direct, faulted: faulted, shared: sharedTurn{Pool: shared, turns: faulted}, fault: fault,
		admission: admission, timer: timed(admission), clock: clock, logs: logs}
	seedWaiting(t, direct, outcomeRoot, "A")
	return r
}

func openOutcomePool(t *testing.T, dsn string) *pgxpool.Pool {
	t.Helper()
	config, err := pg.PoolConfig(dsn)
	if err != nil {
		t.Fatalf("configure a pool: %v", err)
	}
	pool, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatalf("open a pool: %v", err)
	}
	t.Cleanup(pool.Close)
	return pool
}

// owe applies on pool an event of outcomeRoot at seq that renames it, a fact that owes a pass.
func (r *outcomeRig) owe(t *testing.T, pool store.TxPool, seq int64) {
	t.Helper()
	applyUnsettled(t, pool, "dispatch", fmt.Sprintf("rename-%d", seq), intake.DispatchIssue{Key: outcomeRoot, ResolvedRepo: "acme/widgets",
		Seq: seq, Type: "issue.updated", Status: "todo", Title: fmt.Sprintf("renamed %d", seq), Rank: "A", HandedOver: handed}, engineStub{}, r.admission)
}

// tick applies the controller tick, a listed fact that runs its own pass, on the faulted pool, as
// these tests apply it.
func (r *outcomeRig) tick(id string, handlers ...intake.Handler) <-chan error {
	return applying(r.faulted, "controller", id, intake.ControllerTick{}, append(handlers, engineStub{}, r.admission)...)
}

// applying applies fact on pool on a goroutine of its own, so the test can meet its fault or its
// lock meanwhile, and answers ApplyFact's error on the channel it returns.
func applying(pool store.TxPool, source, id string, fact intake.Fact, handlers ...intake.Handler) <-chan error {
	done := make(chan error, 1)
	go func() {
		_, err := intake.ApplyFact(context.Background(), testpg.ForProject(pool), source, id, fact, handlers...)
		done <- err
	}()
	return done
}

// wantPasses fails the test unless the timer was told of exactly want, in order.
func (r *outcomeRig) wantPasses(t *testing.T, when string, want ...PassReport) {
	t.Helper()
	if _, got := r.timer.told(); !slices.Equal(got, want) {
		t.Fatalf("%s, the timer was told of the passes %+v, want %+v", when, got, want)
	}
}

// waitPasses waits until the timer has been told of n passes.
func (r *outcomeRig) waitPasses(t *testing.T, what string, n int) {
	t.Helper()
	testwait.Until(t, what, func() ([]PassReport, bool) {
		_, passes := r.timer.told()
		return passes, len(passes) == n
	})
}

// passLines is admission's pass lines, in order, each as "<fact> paid=<count>".
func (r *outcomeRig) passLines(t *testing.T) []string {
	t.Helper()
	var lines []string
	for _, line := range loggedAs(t, r.logs, "admission: pass") {
		lines = append(lines, fmt.Sprintf("%v paid=%v", line["fact"], line["paid"]))
	}
	return lines
}

// wantLines fails the test unless admission wrote exactly want as its pass lines (passLines).
func (r *outcomeRig) wantLines(t *testing.T, when string, want ...string) {
	t.Helper()
	if got := r.passLines(t); !slices.Equal(got, want) {
		t.Fatalf("%s, admission wrote the pass lines %q, want %q", when, got, want)
	}
}

// waitLines waits until admission has written n pass lines: a pass's line is written by a commit
// hook that runs after the hook that tells the timer, on the watcher's goroutine for a commit whose
// outcome was unknown.
func (r *outcomeRig) waitLines(t *testing.T, what string, n int) {
	t.Helper()
	testwait.Until(t, what, func() ([]string, bool) {
		lines := r.passLines(t)
		return lines, len(lines) == n
	})
}

// wantCounts fails the test unless admission holds the owed count owed and the count paid paid.
func (r *outcomeRig) wantCounts(t *testing.T, when string, owed, paid uint64) {
	t.Helper()
	if gotOwed, gotPaid := owedCounts(r.admission); gotOwed != owed || gotPaid != paid {
		t.Fatalf("%s, the owed count is %d and the count paid %d, want %d and %d", when, gotOwed, gotPaid, owed, paid)
	}
}

// If this test fails because it is brittle, delete it.
// A listed pass whose commit landed while the store could not say so hands the fact turn on with
// its report still waiting for the store, and an owed pass the timer applies from the pass before
// it takes the turn next. That owed pass runs no pass: the tick held the fact lock until its commit,
// so the owed pass's start under the lock is the latest the tick can have ended, which its commit
// reports to the timer with nothing paid and no line, where it would otherwise run its pass at
// once, inside the tick's rest. Ordinary facts go on owing meanwhile; the next owed pass, measured
// from that bound, runs and pays them; and the tick's own report, once the store answers, pays the
// count it read, lowers nothing paid and replaces no newer pass.
func TestAnOwedPassAfterAListedPassWhoseOutcomeIsUnknownRunsNoPassInsideItsRest(t *testing.T) {
	t.Parallel()
	r := newOutcomeRig(t)
	r.owe(t, r.direct, 2)

	r.clock.Set(second(1))
	fired := r.fault.Cut(outcomeFactMatch, testdb.CutAfterCommitRefusing)
	tick := r.tick("tick-outcome-unknown")
	testdb.Met(t, fired)
	r.clock.Set(second(2))
	owed := applying(r.shared, "owed-pass", "owed-after-the-tick", intake.OwedPass{}, r.admission)
	if err := testwait.Receive(t, "the tick to return", tick); !errors.Is(err, pg.ErrCommitOutcomeUnknown) {
		t.Fatalf("the tick whose commit landed while the store refused = %v, want pg.ErrCommitOutcomeUnknown", err)
	}
	if err := testwait.Receive(t, "the owed pass to return", owed); err != nil {
		t.Fatalf("the owed pass after the tick = %v, want nil", err)
	}

	bound := PassReport{Fact: "intake.ControllerTick", Began: second(1), Ended: second(2)}
	r.wantPasses(t, "after the owed pass that followed the tick whose outcome was unknown", bound)
	r.wantLines(t, "after the owed pass that followed the tick whose outcome was unknown")
	r.wantCounts(t, "after the owed pass that followed the tick whose outcome was unknown", 1, 0)

	r.owe(t, r.direct, 3)
	r.wantCounts(t, "after an event that owed while the tick's report waited", 2, 0)
	r.clock.Set(second(5))
	applyOwedPass(t, r.direct, r.admission, second(1))
	owedPass := PassReport{Fact: "intake.OwedPass", Owed: true, Began: second(5), Ended: second(5), Paid: 2}
	r.wantPasses(t, "after the owed pass measured from the tick's bound", bound, owedPass)
	r.wantLines(t, "after the owed pass measured from the tick's bound", "intake.OwedPass paid=2")

	r.fault.Refuse(false)
	r.waitPasses(t, "the tick's report once the store says it committed", 3)
	r.waitLines(t, "the tick's pass line once the store says it committed", 2)
	r.wantPasses(t, "once the tick's report came", bound, owedPass,
		PassReport{Fact: "intake.ControllerTick", Began: second(1), Ended: second(5), Paid: 1})
	r.wantCounts(t, "once the tick's report came", 2, 2)
	if _, _, last := r.admission.OwedPasses(); last != owedPass {
		t.Fatalf("once the tick's report came, the last pass is %+v, want the newer owed pass %+v", last, owedPass)
	}

	r.owe(t, r.direct, 4)
	r.clock.Set(second(10))
	applyOwedPass(t, r.direct, r.admission, second(5))
	r.wantLines(t, "after the owed pass that followed the tick's report", "intake.OwedPass paid=2", "intake.ControllerTick paid=1",
		"intake.OwedPass paid=3")
	r.wantCounts(t, "after the owed pass that followed the tick's report", 3, 3)
}

func TestAnOwedPassBoundsARecoveryWhoseCommitOutcomeIsUnknown(t *testing.T) {
	t.Parallel()
	r := newOutcomeRig(t)
	r.owe(t, r.direct, 2)
	r.clock.Set(second(1))
	fired := r.fault.Cut(outcomeFactMatch, testdb.CutAfterCommitRefusing)
	recovery := make(chan error, 1)
	go func() {
		recovery <- store.Transact(pg.InClass(context.Background(), pg.ClassFacts), testpg.ForProject(r.faulted), func(ctx context.Context, tx pgx.Tx) error {
			if err := testpg.TakeExclusive(ctx, tx); err != nil {
				return err
			}
			_, err := r.admission.Recover(ctx, tx, nil, 0, intake.DispatchConsumerPosition{})
			return err
		})
	}()
	testdb.Met(t, fired)
	r.clock.Set(second(2))
	if err := testwait.Receive(t, "recovery with unknown commit", recovery); !errors.Is(err, pg.ErrCommitOutcomeUnknown) {
		t.Fatalf("recovery returned %v, want unknown commit outcome", err)
	}
	applyOwedPass(t, r.shared, r.admission, time.Time{})
	bound := PassReport{Fact: "admit.Recover", Began: second(1), Ended: second(2)}
	r.wantPasses(t, "after the owed pass bounds recovery", bound)
	r.wantCounts(t, "before recovery's outcome is known", 1, 0)
	r.fault.Refuse(false)
	r.waitPasses(t, "recovery's late commit report", 2)
	r.wantCounts(t, "after recovery committed", 1, 1)
}

// If this test fails because it is brittle, delete it.
// An owed pass whose commit's outcome the store could not say is the pass the next owed pass rests
// from, whatever its event id: a newer owe makes the next owed pass a fact of its own, which ApplyFact
// does not answer as a duplicate, and that fact takes the fact lock as the first owed pass's bound
// and runs no pass. The first owed pass's report, once the store answers, replaces the bound with its
// own end and pays the count it read, and the owed pass measured from it pays the newer owe.
func TestAnOwedPassAfterAnOwedPassWhoseOutcomeIsUnknownRunsNoPassForANewerOwe(t *testing.T) {
	t.Parallel()
	r := newOutcomeRig(t)
	r.owe(t, r.direct, 2)

	r.clock.Set(second(1))
	fired := r.fault.Cut(outcomeFactMatch, testdb.CutAfterCommitRefusing)
	first := applying(r.faulted, "owed-pass", "owed-outcome-unknown", intake.OwedPass{}, r.admission)
	testdb.Met(t, fired)
	if err := testwait.Receive(t, "the first owed pass to return", first); !errors.Is(err, pg.ErrCommitOutcomeUnknown) {
		t.Fatalf("the owed pass whose commit landed while the store refused = %v, want pg.ErrCommitOutcomeUnknown", err)
	}
	r.owe(t, r.direct, 3)
	r.wantCounts(t, "after an event that owed while the first owed pass's report waited", 2, 0)

	r.clock.Set(second(2))
	applyOwedPass(t, r.shared, r.admission, time.Time{})
	bound := PassReport{Fact: "intake.OwedPass", Owed: true, Began: second(1), Ended: second(2)}
	r.wantPasses(t, "after the owed pass for the newer owe", bound)
	r.wantLines(t, "after the owed pass for the newer owe")
	r.wantCounts(t, "after the owed pass for the newer owe", 2, 0)

	r.fault.Refuse(false)
	r.waitPasses(t, "the first owed pass's report once the store says it committed", 2)
	r.waitLines(t, "the first owed pass's line once the store says it committed", 1)
	firstPass := PassReport{Fact: "intake.OwedPass", Owed: true, Began: second(1), Ended: second(2), Paid: 1}
	r.wantPasses(t, "once the first owed pass's report came", bound, firstPass)
	r.wantCounts(t, "once the first owed pass's report came", 2, 1)
	if _, _, last := r.admission.OwedPasses(); last != firstPass {
		t.Fatalf("once the first owed pass's report came, the last pass is %+v, want its own report %+v", last, firstPass)
	}

	r.clock.Set(second(4))
	applyOwedPass(t, r.direct, r.admission, second(1))
	r.wantPasses(t, "after the owed pass measured from the first", bound, firstPass,
		PassReport{Fact: "intake.OwedPass", Owed: true, Began: second(4), Ended: second(4), Paid: 2})
	r.wantLines(t, "after the owed pass measured from the first", "intake.OwedPass paid=1", "intake.OwedPass paid=2")
	r.wantCounts(t, "after the owed pass measured from the first", 2, 2)
}

// If this test fails because it is brittle, delete it.
// A cut tick pays and reports nothing. The proxy closes the connection without sending COMMIT,
// but the one-second status read can end before PostgreSQL finishes rolling back.
// If the read confirms the abort, the owed pass runs at once. If the outcome is unknown, the
// next owed pass bounds the tick's end and leaves the debt for the pass measured from that bound.
func TestAnOwedPassAfterAListedPassThatDidNotCommitRunsItsPass(t *testing.T) {
	t.Parallel()
	r := newOutcomeRig(t)
	r.owe(t, r.direct, 2)

	r.clock.Set(second(1))
	fired := r.fault.Cut(outcomeFactMatch, testdb.CutBeforeCommit)
	tick := r.tick("tick-cut-before-commit")
	testdb.Met(t, fired)
	err := testwait.Receive(t, "the tick to return", tick)
	if err == nil {
		t.Fatal("the tick whose commit never reached the server returned nil")
	}
	r.wantPasses(t, "after the tick that did not commit")
	r.wantLines(t, "after the tick that did not commit")
	r.wantCounts(t, "after the tick that did not commit", 1, 0)

	paidAt := second(2)
	r.clock.Set(paidAt)
	applyOwedPass(t, r.direct, r.admission, time.Time{})
	var reports []PassReport
	if errors.Is(err, pg.ErrCommitOutcomeUnknown) {
		bound := PassReport{Fact: "intake.ControllerTick", Began: second(1), Ended: second(2)}
		r.wantPasses(t, "after the owed pass that bounded the cut tick", bound)
		r.wantLines(t, "after the owed pass that bounded the cut tick")
		r.wantCounts(t, "after the owed pass that bounded the cut tick", 1, 0)
		reports = append(reports, bound)

		paidAt = second(5)
		r.clock.Set(paidAt)
		applyOwedPass(t, r.direct, r.admission, bound.Began)
	}
	reports = append(reports, PassReport{Fact: "intake.OwedPass", Owed: true, Began: paidAt, Ended: paidAt, Paid: 1})
	r.wantPasses(t, "after the owed pass paid", reports...)
	r.wantLines(t, "after the owed pass paid", "intake.OwedPass paid=1")
	r.wantCounts(t, "after the owed pass paid", 1, 1)
}

// commitGate holds on the server the commit of each transaction that writes commit_gate: a deferred
// constraint trigger takes, at COMMIT, an advisory lock the gate's own connection holds, so such a
// commit stays in progress, holding the fact lock, until the test opens the gate, and aborts there
// once the test has written commit_gate_abort.
type commitGate struct {
	direct *pgxpool.Pool
	holder *pgxpool.Conn
	pid    int32
	opened sync.Once
}

// commitGateKey is the advisory lock the gate holds, in the clone's own database.
const commitGateKey = 86730

func newCommitGate(t *testing.T, direct *pgxpool.Pool) *commitGate {
	t.Helper()
	ctx := context.Background()
	for _, statement := range []string{
		"create table commit_gate (pid int)",
		"create table commit_gate_abort (id int)",
		fmt.Sprintf(`create function commit_gate_wait() returns trigger language plpgsql as $$
begin
	perform pg_advisory_xact_lock(%d);
	if exists (select from commit_gate_abort) then
		raise exception 'the commit gate aborts this commit';
	end if;
	return null;
end
$$`, commitGateKey),
		"create constraint trigger commit_gate_wait after insert on commit_gate deferrable initially deferred for each row execute function commit_gate_wait()",
	} {
		if _, err := direct.Exec(ctx, statement); err != nil {
			t.Fatalf("create the commit gate: %v", err)
		}
	}
	holder, err := direct.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire the gate's connection: %v", err)
	}
	g := &commitGate{direct: direct, holder: holder}
	t.Cleanup(func() {
		g.open(t)
		holder.Release()
	})
	if err := holder.QueryRow(ctx, "select pg_backend_pid() from (select pg_advisory_lock($1)) held", commitGateKey).Scan(&g.pid); err != nil {
		t.Fatalf("close the commit gate: %v", err)
	}
	return g
}

// gateWrite is a fact's handler that writes commit_gate, so the fact's commit waits at the gate
// (commitGate), and stores in pid the backend that runs the fact's transaction.
type gateWrite struct{ pid *atomic.Int32 }

func (w gateWrite) Apply(ctx context.Context, tx pgx.Tx, _ intake.Fact) (intake.Result, error) {
	var pid int32
	if err := tx.QueryRow(ctx, "insert into commit_gate select pg_backend_pid() returning pid").Scan(&pid); err != nil {
		return intake.Result{}, err
	}
	w.pid.Store(pid)
	return intake.Result{}, nil
}

// waitBlockedBy waits until the backend pid waits on a lock blocker holds (pg_blocking_pids).
func (g *commitGate) waitBlockedBy(t *testing.T, what string, pid func() int32, blocker int32) {
	t.Helper()
	testwait.Eventually(t, what, func() bool {
		var blocked bool
		if err := g.direct.QueryRow(context.Background(), "select exists (select from pg_stat_activity where pid = $1 and $2::int = any(pg_blocking_pids(pid)))",
			pid(), blocker).Scan(&blocked); err != nil {
			t.Fatalf("read whether backend %d waits on backend %d: %v", pid(), blocker, err)
		}
		return blocked
	})
}

// waitBehind waits until some backend waits on a lock the backend blocker holds.
func (g *commitGate) waitBehind(t *testing.T, what string, blocker int32) {
	t.Helper()
	testwait.Eventually(t, what, func() bool {
		var blocked bool
		if err := g.direct.QueryRow(context.Background(), "select exists (select from pg_stat_activity where $1::int = any(pg_blocking_pids(pid)))",
			blocker).Scan(&blocked); err != nil {
			t.Fatalf("read whether a backend waits on backend %d: %v", blocker, err)
		}
		return blocked
	})
}

// abort makes the commit the gate holds abort once the gate opens.
func (g *commitGate) abort(t *testing.T) {
	t.Helper()
	if _, err := g.direct.Exec(context.Background(), "insert into commit_gate_abort values (1)"); err != nil {
		t.Fatalf("make the gate abort its commit: %v", err)
	}
}

// open lets the commit the gate holds go on.
func (g *commitGate) open(t *testing.T) {
	t.Helper()
	g.opened.Do(func() {
		if _, err := g.holder.Exec(context.Background(), "select pg_advisory_unlock($1)", commitGateKey); err != nil {
			t.Errorf("open the commit gate: %v", err)
		}
	})
}

// rows is how many rows of commit_gate have committed.
func (g *commitGate) rows(t *testing.T) int {
	t.Helper()
	var n int
	if err := g.direct.QueryRow(context.Background(), "select count(*) from commit_gate").Scan(&n); err != nil {
		t.Fatalf("count commit_gate: %v", err)
	}
	return n
}

// If this test fails because it is brittle, delete it.
// A listed pass whose transaction is still committing on the server when its connection is lost
// leaves the store unable to say its outcome, so ApplyFact returns while the transaction still
// holds the fact lock, and the moment it returned is no bound on its commit. The owed pass applied
// next waits on that lock and takes it only once the transaction ends, so its start under the lock
// is the latest the tick can have ended: it runs no pass and its commit reports that bound, not the
// moment the tick returned. A tick that then commits reports itself once the store says so, and
// pays; a tick that then aborts reports nothing, and the owed pass measured from the bound runs and
// pays, so the bound leaves nothing behind.
func TestAnOwedPassBehindAPassStillCommittingTakesTheLockAsTheEndOfThatPass(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		aborts bool
	}{
		{name: "the tick commits", aborts: false},
		{name: "the tick does not commit", aborts: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newOutcomeRig(t)
			gate := newCommitGate(t, r.direct)
			r.owe(t, r.direct, 2)

			r.clock.Set(second(1))
			var pid atomic.Int32
			tick := r.tick("tick-still-committing", gateWrite{pid: &pid})
			gate.waitBlockedBy(t, "the tick's commit to wait at the commit gate", pid.Load, gate.pid)
			r.fault.Refuse(true)
			if err := testwait.Receive(t, "the tick to return", tick); !errors.Is(err, pg.ErrCommitOutcomeUnknown) {
				t.Fatalf("the tick whose commit was still in progress = %v, want pg.ErrCommitOutcomeUnknown", err)
			}
			r.wantPasses(t, "when the tick returned")

			r.clock.Set(second(2))
			owed := applying(r.shared, "owed-pass", "owed-behind-the-tick", intake.OwedPass{}, r.admission)
			gate.waitBehind(t, "the owed pass to wait on the fact lock the tick's transaction holds", pid.Load())
			r.clock.Set(second(3))
			if row.aborts {
				gate.abort(t)
			}
			gate.open(t)
			if err := testwait.Receive(t, "the owed pass to return", owed); err != nil {
				t.Fatalf("the owed pass behind the tick = %v, want nil", err)
			}
			committed := 1
			if row.aborts {
				committed = 0
			}
			if n := gate.rows(t); n != committed {
				t.Fatalf("commit_gate holds %d rows once the tick's transaction ended, want %d", n, committed)
			}
			bound := PassReport{Fact: "intake.ControllerTick", Began: second(1), Ended: second(3)}
			r.wantPasses(t, "after the owed pass that took the lock as the tick's transaction ended", bound)
			r.wantLines(t, "after the owed pass that took the lock as the tick's transaction ended")
			r.wantCounts(t, "after the owed pass that took the lock as the tick's transaction ended", 1, 0)

			r.fault.Refuse(false)
			if row.aborts {
				r.clock.Set(second(4))
				applyOwedPass(t, r.direct, r.admission, second(1))
				r.wantPasses(t, "after the owed pass measured from the bound of the tick that did not commit", bound,
					PassReport{Fact: "intake.OwedPass", Owed: true, Began: second(4), Ended: second(4), Paid: 1})
				r.wantLines(t, "after the owed pass measured from the bound of the tick that did not commit", "intake.OwedPass paid=1")
				r.wantCounts(t, "after the owed pass measured from the bound of the tick that did not commit", 1, 1)
				return
			}
			r.waitPasses(t, "the tick's report once the store says it committed", 2)
			r.waitLines(t, "the tick's pass line once the store says it committed", 1)
			tickPass := PassReport{Fact: "intake.ControllerTick", Began: second(1), Ended: second(3), Paid: 1}
			r.wantPasses(t, "once the tick's report came", bound, tickPass)
			r.wantLines(t, "once the tick's report came", "intake.ControllerTick paid=1")
			r.wantCounts(t, "once the tick's report came", 1, 1)
			if _, _, last := r.admission.OwedPasses(); last != tickPass {
				t.Fatalf("once the tick's report came, the last pass is %+v, want the tick's own report %+v", last, tickPass)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
// A fact applied inside a transaction already open joins it under a savepoint, so the pass it runs
// commits, or does not, with the open transaction, whose commit's outcome the store may not say. A
// joined pass that committed with it is the pass the owed pass rests from, so the owed pass applied
// next runs no pass and reports the joined pass's bound; a joined fact rolled back to its savepoint
// ran no pass that can commit, so it leaves nothing to rest from, and the owed pass runs and pays.
func TestAJoinedPassIsRestedFromOnlyWhereItsSavepointKeptIt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		fails bool
	}{
		{name: "the joined fact commits with its outer transaction", fails: false},
		{name: "the joined fact is rolled back to its savepoint", fails: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newOutcomeRig(t)
			r.owe(t, r.direct, 2)

			r.clock.Set(second(1))
			fired := r.fault.Cut(outcomeFactMatch, testdb.CutAfterCommitRefusing)
			// The fact joins a transaction the runner opened, as every production join does.
			err := store.TransactScoped(context.Background(), r.faulted, "the outer transaction", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
				if _, err := record.NewStore().MarkProcessed(ctx, tx, "test", "the-outer-transaction"); err != nil {
					return err
				}
				handlers := []intake.Handler{engineStub{}, r.admission}
				if row.fails {
					handlers = append(handlers, failingHandler{})
				}
				_, err := intake.ApplyFact(ctx, r.faulted, "controller", "joined-tick", intake.ControllerTick{}, handlers...)
				if row.fails {
					if err == nil {
						return errors.New("the joined fact applied, want its handler's error")
					}
					return nil
				}
				return err
			})
			testdb.Met(t, fired)
			if !errors.Is(err, pg.ErrCommitOutcomeUnknown) {
				t.Fatalf("the outer transaction whose commit landed while the store refused = %v, want pg.ErrCommitOutcomeUnknown", err)
			}

			r.clock.Set(second(2))
			applyOwedPass(t, r.direct, r.admission, time.Time{})
			if row.fails {
				r.wantPasses(t, "after the owed pass that followed a joined fact rolled back to its savepoint",
					PassReport{Fact: "intake.OwedPass", Owed: true, Began: second(2), Ended: second(2), Paid: 1})
				r.wantLines(t, "after the owed pass that followed a joined fact rolled back to its savepoint", "intake.OwedPass paid=1")
				r.wantCounts(t, "after the owed pass that followed a joined fact rolled back to its savepoint", 1, 1)
				return
			}
			bound := PassReport{Fact: "intake.ControllerTick", Began: second(1), Ended: second(2)}
			r.wantPasses(t, "after the owed pass that followed the joined tick", bound)
			r.wantLines(t, "after the owed pass that followed the joined tick")
			r.wantCounts(t, "after the owed pass that followed the joined tick", 1, 0)

			r.fault.Refuse(false)
			r.waitPasses(t, "the joined tick's report once the store says its outer transaction committed", 2)
			r.wantPasses(t, "once the joined tick's report came", bound,
				PassReport{Fact: "intake.ControllerTick", Began: second(1), Ended: second(2), Paid: 1})
			r.wantCounts(t, "once the joined tick's report came", 1, 1)
		})
	}
}
