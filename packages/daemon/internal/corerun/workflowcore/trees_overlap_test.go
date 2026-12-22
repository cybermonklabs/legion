package workflowcore_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core"
	composed "github.com/sjawhar/legion/daemon/internal/core/daemon"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// The issues of the rig's project these tests add beside the rig's issue (issueKey, the root of
// its own tree): a root of another tree, a root whose earlier apply leaves the project's outage row
// in place, and a child in the rig's issue's tree.
const (
	otherTree   = "LEGION-219"
	earlierRoot = "LEGION-220"
	sameTree    = "LEGION-221"
)

// overlapBound is how long the test waits for an apply to commit or to be seen waiting: a bound on
// the scheduler, not a wait the test needs to pass, since either outcome ends the wait at once.
const overlapBound = time.Minute

// errWaited is the answer of an apply that waited on the apply the test holds, or on the lock a
// transaction of the test's own holds.
var errWaited = errors.New("the apply waited")

// coreOf is the adapter a runner drives.
type coreOf = corerun.Core[composed.WorkflowState, composed.WorkflowEvent, composed.WorkflowEffect]

// Two composed applies of issues of different trees of one project overlap: while the apply of the
// rig's issue is held inside its transaction, after its step saved its state and before its commit,
// the apply of another tree's issue commits its receipt and its points, the held apply's receipt
// still unseen by any other connection; once let go, the held apply commits too, and each commits
// once. The project's earlier apply of a third root left its outage row in place, so the overlap
// measured is the steady state, not two first inserts of that row.
//
//   - The held apply is a planner's report that opens the step obligation of its next task, or the
//     delivery of such an obligation's work point.
//   - A transaction of the test's own holding the project's outage row as an outage step holds it
//     (FOR NO KEY UPDATE) holds back no ordinary apply, and holds back the real join of an outage
//     point: the positive control that the row is the one it holds.
//   - The control plants the lock every apply took before the split per issue, the project's
//     core_obligation_tables row FOR UPDATE: the other tree's report then waits on the held apply,
//     on that row, and the check fails.
func TestComposedAppliesOfDifferentTreesInOneProjectOverlap(t *testing.T) {
	t.Parallel()
	t.Run("a report of another tree commits while a report is held", func(t *testing.T) {
		t.Parallel()
		r, first, other := treesRig(t)
		if err := r.overlap(reportApply(issueKey, first), reportApply(otherTree, other), nil); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("a report of another tree commits while a work point is delivered", func(t *testing.T) {
		t.Parallel()
		r, first, other := treesRig(t)
		r.applyTo(issueKey, first.Key, workflow.NewReport(0, first))
		work := r.pointOf(issueKey, composed.PointWork)
		r.clock.Set(wall(work.Due + limits.Runner))
		if err := r.overlap(pointApply(work), reportApply(otherTree, other), nil); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("the held outage row blocks an outage join but not a report", func(t *testing.T) {
		t.Parallel()
		r, first, other := treesRig(t)
		r.applyTo(issueKey, first.Key, workflow.NewReport(0, first))
		ctx := t.Context()
		holder, err := r.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = holder.Rollback(context.Background()) }()
		var holderPID int32
		if err := holder.QueryRow(ctx, `select pg_backend_pid() from core_obligation_tables where core = $1 and project = $2 for no key update`,
			workflowcore.Name, rigProject).Scan(&holderPID); err != nil {
			t.Fatalf("hold the project's outage row: %v", err)
		}
		report := reportApply(otherTree, other)
		if _, err := r.whileHeld(holderPID, func(ctx context.Context) error { return report.apply(ctx, r.runner()) }); err != nil {
			t.Fatalf("the report of %s while another transaction holds the outage row: %v", otherTree, err)
		}
		if err := r.committed(report, 3); err != nil {
			t.Fatal(err)
		}
		outage := r.pointOf(issueKey, composed.PointOutage)
		r.clock.Set(wall(outage.Due + limits.Runner))
		join := pointApply(outage)
		joined, err := r.whileHeld(holderPID, func(ctx context.Context) error { return join.apply(ctx, r.runner()) })
		if !errors.Is(err, errWaited) || !strings.Contains(err.Error(), "core_obligation_tables") {
			t.Fatalf("the outage point of %s while another transaction holds the outage row answered %v; want it waiting on that row", issueKey, err)
		}
		if err := holder.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
		if err := testwait.ReceiveWithin(t, overlapBound, "the outage join", "once the row is let go the join commits", joined); err != nil {
			t.Fatalf("the outage point of %s once the outage row was let go: %v", issueKey, err)
		}
		if err := r.committed(join, 0); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("control: the project row locked on every apply holds back the report of another tree", func(t *testing.T) {
		t.Parallel()
		r, first, other := treesRig(t)
		err := r.overlap(reportApply(issueKey, first), reportApply(otherTree, other),
			func(c workflowcore.ComposedCore) coreOf { return projectRowLocked{c} })
		if !errors.Is(err, errWaited) || !strings.Contains(err.Error(), "core_obligation_tables") {
			t.Fatalf("the check of the runner that locks the project row answered %v; want the other tree's report waiting on that row", err)
		}
		t.Logf("the check caught the project row lock: %v", err)
	})
}

func TestLoadLocksTheOutagePointBeforeImage(t *testing.T) {
	t.Parallel()
	r, report := planned(t)
	r.apply(report.Key, workflow.NewReport(0, report))
	outage := r.pointOf(issueKey, composed.PointOutage)
	r.clock.Set(wall(outage.Due + limits.Runner))
	probeCtx, cancel := context.WithTimeout(t.Context(), overlapBound)
	defer cancel()
	// The runner holds its connection. Probe from the pool without its transaction context.
	probe := func() error {
		var one int
		return r.pool.QueryRow(probeCtx, `select 1 from core_obligation_tables
			where core = $1 and project = $2 for no key update nowait`, workflowcore.Name, rigProject).Scan(&one)
	}
	runner := r.runnerOver(r.adapter(), func(c workflowcore.ComposedCore) coreOf {
		return outageLoadProbe{coreOf: c, probe: probe}
	})
	if err := pointApply(outage).apply(probeCtx, runner); err != nil {
		t.Fatal(err)
	}
}

type outageLoadProbe struct {
	coreOf
	probe func() error
}

func (c outageLoadProbe) Load(ctx context.Context, tx pgx.Tx, subject string, event composed.WorkflowEvent,
	kept corerun.Kept[composed.WorkflowEffect],
) (composed.WorkflowState, error) {
	if err := c.probe(); err != nil {
		return composed.WorkflowState{}, fmt.Errorf("before Load the other connection could not lock the outage row: %w", err)
	}
	state, err := c.coreOf.Load(ctx, tx, subject, event, kept)
	if err != nil {
		return composed.WorkflowState{}, err
	}
	var pgErr *pgconn.PgError
	if err := c.probe(); !errors.As(err, &pgErr) || pgErr.Code != "55P03" {
		return composed.WorkflowState{}, fmt.Errorf("after Load the other connection's lock answered %v; want lock_not_available (55P03)", err)
	}
	return state, nil
}

// An outage point for an obligation that has already joined is a no-op. While it waits for
// another tree to join, that tree changes the outage row. The no-op must not write that version
// back: the locked row the step sees must also be the before image used to decide whether to save.
func TestAnOutagePointNoOpDoesNotRewriteAConcurrentJoin(t *testing.T) {
	t.Parallel()
	r, first, other := treesRig(t)
	r.applyTo(issueKey, first.Key, workflow.NewReport(0, first))
	r.applyTo(otherTree, other.Key, workflow.NewReport(0, other))
	a, b := r.pointOf(issueKey, composed.PointOutage), r.pointOf(otherTree, composed.PointOutage)
	r.clock.Set(wall(max(a.Due, b.Due) + limits.Runner))
	ctx, cancel := context.WithTimeout(t.Context(), overlapBound)
	defer cancel()
	if err := pointApply(a).apply(ctx, r.runner()); err != nil {
		t.Fatalf("join the first obligation to the outage: %v", err)
	}
	const version = `select xmin::text from core_obligation_tables where core = $1 and project = $2`
	var original, joined string
	if err := r.pool.QueryRow(ctx, version, workflowcore.Name, rigProject).Scan(&original); err != nil {
		t.Fatal(err)
	}

	var noOp <-chan error
	err := store.TransactScoped(ctx, r.facts, "hold the other tree's outage join open", treelock.ForIssueWork(otherTree), func(joinCtx context.Context, tx pgx.Tx) error {
		if err := pointApply(b).apply(joinCtx, r.runner()); err != nil {
			return fmt.Errorf("join the other tree's obligation: %w", err)
		}
		if err := tx.QueryRow(joinCtx, version, workflowcore.Name, rigProject).Scan(&joined); err != nil {
			return err
		}
		if joined == original {
			return fmt.Errorf("the other tree joined without changing the outage row's version %s", joined)
		}
		// Give the same outage event a fresh key so the real runner steps it instead of
		// replaying its stored receipt. The obligation has already joined, so it emits nothing.
		id := composed.ID{Kind: a.Kind, Subject: a.Subject, Episode: a.Episode}
		event := composed.WorkflowTableEvent(composed.PointEvent(a.Due, id, composed.PointOutage))
		waiter, done := r.startWatchedApply(ctx, func(ctx context.Context, runner *workflowRunner) error {
			result, err := runner.Apply(ctx, issueKey, "check the already joined obligation", event)
			if err != nil {
				return err
			}
			if !result.Spent || result.Repeat || len(result.Effects) != 0 {
				return fmt.Errorf("the no-op outage event did not spend a fresh key with no effects: %+v", result)
			}
			return nil
		})
		noOp = done
		r.waitForApplyLock(ctx, "the no-op outage point's locked read", done, `select exists (
			select 1 from pg_stat_activity where pid = $1 and $2 = any(pg_blocking_pids(pid))
			and query like '%core_obligation_tables%for no key update%')`, waiter, int32(tx.Conn().PgConn().PID()))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := testwait.ReceiveWithin(t, overlapBound, "the no-op outage apply", "it commits after the other tree's join", noOp); err != nil {
		t.Fatal(err)
	}
	var after string
	if err := r.pool.QueryRow(ctx, version, workflowcore.Name, rigProject).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if after != joined {
		t.Fatalf("the no-op outage apply rewrote the other tree's outage row: version %s, want %s", after, joined)
	}
}

// ComposedPeak is process-wide, so this test is serial. A report of another tree can commit
// while a report is held, but a child of the held issue's tree must wait before it composes.
func TestComposedAppliesOfDifferentIssuesInOneTreeSerialize(t *testing.T) {
	t.Run("control: without the tree key the child overlaps", func(t *testing.T) {
		r, first, _ := treesRig(t)
		child := r.plannedAs(sameTree, issueKey, "child-plan", first)
		second := reportApply(sameTree, child)
		second.apply = func(ctx context.Context, runner *workflowRunner) error {
			// Keep the shared barrier and both applies' real writes. Omit the caller's tree
			// key and waive the fences that would otherwise turn this into an exclusive retry.
			return store.TransactScoped(ctx, r.facts, "apply the child report without its tree key", treelock.SharedUnfencedForTests(),
				func(ctx context.Context, tx pgx.Tx) error {
					_, err := runner.ApplyIn(ctx, tx, sameTree, child.Key, workflowcore.Event(sameTree, workflow.NewReport(0, child)))
					return err
				})
		}
		if err := r.overlap(reportApply(issueKey, first), second, nil); err != nil {
			t.Fatalf("without the tree key the child must commit before its parent is released: %v", err)
		}
	})
	t.Run("another tree composes while the child waits for the tree key", func(t *testing.T) {
		r, first, other := treesRig(t)
		child := r.plannedAs(sameTree, issueKey, "child-plan", first)
		// Discard the fixture's applies. Each reading starts the next window at the
		// number still active, so after the other tree commits that number is one.
		treelock.Minute(epoch)
		parent := reportApply(issueKey, first)
		h, err := r.holdApply(parent, nil)
		if err != nil {
			t.Fatal(err)
		}
		released := false
		defer func() {
			if !released {
				h.finish(t)
			}
		}()
		if got := treelock.Minute(epoch).ComposedPeak; got != 1 {
			t.Errorf("composed peak with only the parent held = %d; want 1", got)
		}
		independent := reportApply(otherTree, other)
		if _, err := r.whileHeld(h.pid, func(ctx context.Context) error { return independent.apply(ctx, r.runner()) }); err != nil {
			t.Fatalf("the report of %s did not commit before releasing %s: %v", otherTree, issueKey, err)
		}
		if err := r.committed(independent, 3); err != nil {
			t.Fatal(err)
		}
		if got := r.spent(parent); got != 0 {
			t.Fatalf("the held parent already has %d visible receipts; want none", got)
		}
		if got := treelock.Minute(epoch).ComposedPeak; got != 2 {
			t.Errorf("composed peak after the other tree committed and before releasing the parent = %d; want 2", got)
		}

		ctx, cancel := context.WithTimeout(t.Context(), overlapBound)
		defer cancel()
		report := reportApply(sameTree, child)
		waiter, waiting := r.startWatchedApply(ctx, report.apply)
		r.waitForApplyLock(ctx, "the child report on the parent's tree key", waiting, `select exists (select 1 from pg_locks l
			where l.pid = $1 and not l.granted and l.locktype = 'advisory' and l.classid = 1208003 and l.objsubid = 2
			and l.objid::bigint = (hashtext('tree/' || $3::text)::bigint + 4294967296) % 4294967296
			and $2 = any(pg_blocking_pids(l.pid)))`, waiter, h.pid, issueKey)
		if got := treelock.Minute(epoch).ComposedPeak; got != 1 {
			t.Errorf("composed peak while the child waits for the parent's tree key = %d; want 1", got)
		}
		if err := r.committed(report, -1); err != nil {
			t.Fatalf("while the child waits: %v", err)
		}
		released = true
		h.finish(t)
		if err := testwait.ReceiveWithin(t, overlapBound, "the report of the held issue's tree", "it commits once the held apply committed", waiting); err != nil {
			t.Fatalf("the report of %s once the held apply committed: %v", sameTree, err)
		}
		for _, a := range []overlapApply{parent, report} {
			if err := r.committed(a, 3); err != nil {
				t.Fatal(err)
			}
		}
	})
}

// treesRig is the rig's issue at planning with its planner's report, beside otherTree, a root of
// another tree of the project, also at planning, and its planner's report. earlierRoot's planner's
// report is applied first, so the project's outage row stands before either report applies.
func treesRig(t *testing.T) (*rig, workflow.Report, workflow.Report) {
	t.Helper()
	r, first := planned(t)
	other := r.plannedAs(otherTree, otherTree, "other-plan", first)
	earlier := r.plannedAs(earlierRoot, earlierRoot, "earlier-plan", first)
	r.applyTo(earlierRoot, earlier.Key, workflow.NewReport(0, earlier))
	if n := r.count(`select count(*) from core_obligation_tables where core = $1 and project = $2`, workflowcore.Name, rigProject); n != 1 {
		t.Fatalf("after %s's report the project has %d outage rows; want the one the overlap is measured beside", earlierRoot, n)
	}
	return r, first, other
}

// plannedAs seeds issue in tree, a child of the tree's root unless it is the root, at planning with
// its planner's entry 1 raised, as planned seeds the rig's issue, and answers its planner's report:
// first, the rig's issue's, under key and its own planner's claim.
func (r *rig) plannedAs(issue, tree, key string, first workflow.Report) workflow.Report {
	r.t.Helper()
	seeded := record.Issue{Key: issue, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: tree,
		Project: rigProject, Title: issue, Phase: phase.Planning, Generation: 7, Status: "in_progress", Rank: "U", LastDispatchSeq: 1}
	if tree != issue {
		seeded.Parent = &tree
	}
	recordtest.Seed(r.t, r.pool, seeded, phase.Planning)
	var planner claim.Token
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		run, err := recordtest.SeedEntry(ctx, tx, record.NewStore(), issue, claim.RolePlanner,
			record.RunEntry{Entry: 1, Task: "plan the work", Given: "plan the work"}, epoch.Add(-time.Hour))
		if err == nil {
			planner = run.Claim
		}
		return err
	})
	report := first
	report.Key, report.Claim = key, string(planner)
	return report
}

// applyTo applies e to issue under key on a new runner, failing the test on its error.
func (r *rig) applyTo(issue, key string, e workflow.Event) {
	r.t.Helper()
	if _, err := r.runner().Apply(r.t.Context(), issue, key, workflowcore.Event(issue, e)); err != nil {
		r.t.Fatalf("apply %s to %s: %v", key, issue, err)
	}
}

// pointOf is the point p of the one obligation of issue the outbox holds queued, as the outbox's
// core-point lane hands it to the runner (workflowcore.PointOf).
func (r *rig) pointOf(issue string, p composed.Point) corerun.Point {
	r.t.Helper()
	var body []byte
	if err := r.pool.QueryRow(r.t.Context(), `select payload from outbox where kind = $1 and issue = $2 and payload->>'point' = $3`,
		string(record.OutboxKindCorePoint), issue, string(p)).Scan(&body); err != nil {
		r.t.Fatalf("read the %s point of %s: %v", p, issue, err)
	}
	var carried record.CorePoint
	if err := json.Unmarshal(body, &carried); err != nil {
		r.t.Fatal(err)
	}
	point, err := workflowcore.PointOf(issue, carried)
	if err != nil {
		r.t.Fatal(err)
	}
	return point
}

// overlapApply is one apply of the test: its issue, the key it spends, and the apply on runner.
type overlapApply struct {
	issue, key string
	apply      func(ctx context.Context, runner *workflowRunner) error
}

// reportApply is the apply of report to issue.
func reportApply(issue string, report workflow.Report) overlapApply {
	return overlapApply{issue: issue, key: report.Key, apply: func(ctx context.Context, runner *workflowRunner) error {
		_, err := runner.Apply(ctx, issue, report.Key, workflowcore.Event(issue, workflow.NewReport(0, report)))
		return err
	}}
}

// pointApply is the delivery of p, which must apply its event.
func pointApply(p corerun.Point) overlapApply {
	id := composed.ID{Kind: p.Kind, Subject: p.Subject, Episode: p.Episode}
	return overlapApply{issue: p.Issue, key: pointKey(p.Project, id, composed.Point(p.Point)), apply: func(ctx context.Context, runner *workflowRunner) error {
		delivered, err := runner.DeliverPoint(ctx, p)
		if err == nil && !delivered {
			err = fmt.Errorf("the %s point of %s applied nothing", p.Point, p.Issue)
		}
		return err
	}}
}

// overlap holds the apply held (holdApply) and, while it is held, runs other on a new runner
// (whileHeld). It answers nil where other committed its receipt and its points while held's
// receipt stood unseen by another connection, and both committed once after held was let go; and
// errWaited where other waited on held. wrap, where not nil, changes the adapter both runners
// drive.
func (r *rig) overlap(held, other overlapApply, wrap func(workflowcore.ComposedCore) coreOf) error {
	r.t.Helper()
	h, err := r.holdApply(held, wrap)
	if err != nil {
		return err
	}
	done, err := r.whileHeld(h.pid, func(ctx context.Context) error { return other.apply(ctx, r.runnerOver(r.adapter(), wrap)) })
	if err != nil {
		h.finish(r.t)
		<-done
		return err
	}
	if err := r.committed(other, 3); err != nil {
		h.finish(r.t)
		return fmt.Errorf("while %s's apply was held: %w", held.issue, err)
	}
	if n := r.spent(held); n != 0 {
		h.finish(r.t)
		return fmt.Errorf("while %s's apply was held another connection saw its receipt %d times; want none before its commit", held.issue, n)
	}
	h.finish(r.t)
	if n, m := r.spent(held), r.spent(other); n != 1 || m != 1 {
		return fmt.Errorf("once let go %s's apply spent its key %d times and %s's %d; want each once", held.issue, n, other.issue, m)
	}
	return nil
}

// heldApply is an apply the test holds inside its transaction (heldEngine): the backend of its
// transaction, its answer once it ends, and the release that lets it go on to its commit.
type heldApply struct {
	pid     int32
	done    chan error
	release chan struct{}
}

// finish lets h go and fails the test unless it then commits.
func (h *heldApply) finish(t *testing.T) {
	t.Helper()
	close(h.release)
	if err := testwait.ReceiveWithin(t, overlapBound, "the held apply", "once let go it commits", h.done); err != nil {
		t.Fatalf("the held apply once let go: %v", err)
	}
}

// holdApply starts a's apply on a runner whose engine holds it (heldEngine), wrap changing its
// adapter where not nil, and answers once it is held.
func (r *rig) holdApply(a overlapApply, wrap func(workflowcore.ComposedCore) coreOf) (*heldApply, error) {
	r.t.Helper()
	records := record.NewStore()
	engine := &heldEngine{Engine: r.engine(records), issue: a.issue, reached: make(chan int32, 1), release: make(chan struct{})}
	runner := r.runnerOver(workflowcore.New(records, engine), wrap)
	done := make(chan error, 1)
	go func() { done <- a.apply(r.t.Context(), runner) }()
	select {
	case pid := <-engine.reached:
		return &heldApply{pid: pid, done: done, release: engine.release}, nil
	case err := <-done:
		return nil, fmt.Errorf("the apply of %s ended (%v) before its carriers wrote to the outbox, where the test holds it", a.issue, err)
	case <-time.After(overlapBound):
		return nil, fmt.Errorf("the apply of %s did not reach its carriers within %s", a.issue, overlapBound)
	}
}

// runnerOver is a new runner of c on the rig's clock, its adapter changed by wrap where not nil.
func (r *rig) runnerOver(c workflowcore.Core, wrap func(workflowcore.ComposedCore) coreOf) *workflowRunner {
	if wrap == nil {
		return workflowcore.Runner(r.facts, c).WithClock(r.clock)
	}
	return corerun.NewComposed[composed.WorkflowState, composed.WorkflowEvent, composed.WorkflowEffect](r.facts,
		wrap(workflowcore.Composed(c))).WithClock(r.clock)
}

// watchedApplyPool reports the apply's own backend before it can wait on a lock. It keeps the
// rig's fact gate and project. The channel has room for all attempts even when only the first is watched.
type watchedApplyPool struct {
	*store.Pool
	began chan<- int32
}

func (p watchedApplyPool) BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error) {
	tx, err := p.Pool.BeginTx(ctx, options)
	if err == nil {
		p.began <- int32(tx.Conn().PgConn().PID())
	}
	return tx, err
}

func (r *rig) startWatchedApply(ctx context.Context, apply func(context.Context, *workflowRunner) error) (int32, <-chan error) {
	r.t.Helper()
	began, done := make(chan int32, treelock.MaxAttempts), make(chan error, 1)
	runner := workflowcore.Runner(watchedApplyPool{r.facts, began}, r.adapter()).WithClock(r.clock)
	go func() { done <- apply(ctx, runner) }()
	select {
	case pid := <-began:
		return pid, done
	case err := <-done:
		r.t.Fatalf("the apply answered %v before its backend could be watched", err)
	case <-ctx.Done():
		r.t.Fatalf("the apply did not open a transaction to watch: %v", ctx.Err())
	}
	return 0, nil
}

func (r *rig) waitForApplyLock(ctx context.Context, what string, done <-chan error, query string, args ...any) {
	r.t.Helper()
	if !testwait.Holds(overlapBound, testwait.Poll, func() bool {
		select {
		case err := <-done:
			r.t.Fatalf("%s: the apply answered %v before waiting", what, err)
		default:
		}
		var waiting bool
		if err := r.pool.QueryRow(ctx, query, args...).Scan(&waiting); err != nil {
			r.t.Fatalf("read the wait for %s: %v", what, err)
		}
		return waiting
	}) {
		r.t.Fatalf("%s: the apply was not seen waiting within %s", what, overlapBound)
	}
}

// whileHeld runs apply while the transaction of the backend holder stands open, and answers apply's
// answer once it ends, and nil where it ended without error; or errWaited, naming what it waits on,
// where it waits in the pool's fact gate or on a lock holder holds. The channel gives apply's answer
// once it ends.
func (r *rig) whileHeld(holder int32, apply func(context.Context) error) (<-chan error, error) {
	r.t.Helper()
	done := make(chan error, 1)
	go func() { done <- apply(r.t.Context()) }()
	answered := make(chan error, 1)
	var ended bool
	var waits string
	testwait.Holds(overlapBound, testwait.Poll, func() bool {
		select {
		case err := <-done:
			answered <- err
			ended = true
			return true
		default:
		}
		if r.facts.FactGateWaiting() > 0 {
			waits = "the pool's fact gate"
			return true
		}
		waits = r.waitsOn(holder)
		return waits != ""
	})
	switch {
	case ended:
		err := <-answered
		answered <- err
		return answered, err
	case waits != "":
		return done, fmt.Errorf("%w on %s", errWaited, waits)
	}
	return done, fmt.Errorf("the apply neither ended nor was seen waiting within %s", overlapBound)
}

// waitsOn names each lock a backend waits on that holder holds, with the statement it waits in,
// and is empty where none waits on holder.
func (r *rig) waitsOn(holder int32) string {
	r.t.Helper()
	var waits string
	if err := r.pool.QueryRow(r.t.Context(), `select coalesce(string_agg(format('%s %s%s in %L', l.locktype,
			coalesce(c.relname, l.transactionid::text, l.classid::text || '/' || l.objid::text, ''),
			coalesce(' on a row of ' || (select string_agg(distinct tc.relname, ', ') from pg_locks t join pg_class tc on tc.oid = t.relation
				where t.pid = l.pid and t.locktype = 'tuple'), ''),
			a.query), '; '), '')
		from pg_locks l join pg_stat_activity a on a.pid = l.pid left join pg_class c on c.oid = l.relation
		where not l.granted and $1 = any(pg_blocking_pids(l.pid))`, holder).Scan(&waits); err != nil {
		r.t.Fatalf("read what waits on backend %d: %v", holder, err)
	}
	return waits
}

// spent is how many receipts of a's key another connection sees.
func (r *rig) spent(a overlapApply) int {
	return r.count(`select count(*) from core_events where core = $1 and subject = $2 and key = $3`, workflowcore.Name, a.issue, a.key)
}

// committed answers nil where another connection sees a's receipt once, and points core_point rows
// of a's issue where points is 0 or more; and where points is below 0, nil only where it sees
// neither a receipt of a nor a point of its issue.
func (r *rig) committed(a overlapApply, points int) error {
	spent := r.spent(a)
	queued := r.count(`select count(*) from outbox where kind = $1 and issue = $2`, string(record.OutboxKindCorePoint), a.issue)
	switch {
	case points < 0 && spent == 0 && queued == 0:
		return nil
	case points < 0:
		return fmt.Errorf("another connection sees %d receipts of %s's %s and %d of its points", spent, a.issue, a.key, queued)
	case spent != 1 || queued != points && points > 0:
		return fmt.Errorf("another connection sees %d receipts of %s's %s and %d of its points; want one and %d", spent, a.issue, a.key, queued, points)
	}
	return nil
}

// heldEngine is the production engine but for its first outbox write of issue: there it answers
// the backend of the apply's transaction on reached and waits for release. The adapter writes to
// the outbox only in its carriers, which run after the step's save and before the commit
// (corerun's apply), so the held apply holds every lock it took, its saved state among them.
type heldEngine struct {
	workflowcore.Engine
	issue   string
	held    atomic.Bool
	reached chan int32
	release chan struct{}
}

func (h *heldEngine) Enqueue(ctx context.Context, tx pgx.Tx, issue string, payload record.OutboxPayload) error {
	if issue == h.issue && h.held.CompareAndSwap(false, true) {
		var pid int32
		if err := tx.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
			return err
		}
		h.reached <- pid
		select {
		case <-h.release:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return h.Engine.Enqueue(ctx, tx, issue, payload)
}

// projectRowLocked is the production adapter but for the lock every apply took before the split per
// issue: the project's core_obligation_tables row, FOR UPDATE.
type projectRowLocked struct{ workflowcore.ComposedCore }

func (c projectRowLocked) LockComposition(ctx context.Context, tx pgx.Tx, subject string) (core.Time, error) {
	now, err := c.ComposedCore.LockComposition(ctx, tx, subject)
	if err != nil {
		return 0, err
	}
	if _, err := tx.Exec(ctx, `select 1 from core_obligation_tables where core = $1 and project = $2 for update`, workflowcore.Name, rigProject); err != nil {
		return 0, fmt.Errorf("lock the project row: %w", err)
	}
	return now, nil
}
