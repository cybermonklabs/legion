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

// Two composed applies of different issues of one tree run one after the other: while the apply of
// the rig's issue is held inside its transaction, the apply of a child in its tree waits on the
// tree's key, with no receipt and no point seen, and commits once the held apply committed.
func TestComposedAppliesOfDifferentIssuesInOneTreeSerialize(t *testing.T) {
	t.Parallel()
	r, first, _ := treesRig(t)
	child := r.plannedAs(sameTree, issueKey, "child-plan", first)
	h, err := r.holdApply(reportApply(issueKey, first), nil)
	if err != nil {
		t.Fatal(err)
	}
	report := reportApply(sameTree, child)
	waiting, err := r.whileHeld(h.pid, func(ctx context.Context) error { return report.apply(ctx, r.runner()) })
	if !errors.Is(err, errWaited) {
		h.finish(t)
		t.Fatalf("the report of %s, of the held issue's tree, answered %v; want it waiting on the held apply", sameTree, err)
	}
	var onTreeKey bool
	if err := r.pool.QueryRow(t.Context(), `select exists (select 1 from pg_locks l
		where not l.granted and l.locktype = 'advisory' and l.classid = 1208003 and l.objsubid = 2
		and l.objid::bigint = (hashtext('tree/' || $2::text)::bigint + 4294967296) % 4294967296
		and $1 = any(pg_blocking_pids(l.pid)))`, h.pid, issueKey).Scan(&onTreeKey); err != nil {
		t.Fatal(err)
	}
	if !onTreeKey {
		h.finish(t)
		t.Fatalf("the report of %s waits, %v, but not on the key of the tree %s", sameTree, err, issueKey)
	}
	if err := r.committed(report, -1); err != nil {
		h.finish(t)
		t.Fatalf("while it waits: %v", err)
	}
	h.finish(t)
	if err := testwait.ReceiveWithin(t, overlapBound, "the report of the held issue's tree", "it commits once the held apply committed", waiting); err != nil {
		t.Fatalf("the report of %s once the held apply committed: %v", sameTree, err)
	}
	for _, a := range []overlapApply{reportApply(issueKey, first), report} {
		if err := r.committed(a, 3); err != nil {
			t.Fatal(err)
		}
	}
}

func TestSameTreeComposedAppliesOverlapWithoutTheTreeKey(t *testing.T) {
	t.Parallel()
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
