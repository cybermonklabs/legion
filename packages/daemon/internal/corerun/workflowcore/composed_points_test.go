package workflowcore_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core"
	composed "github.com/sjawhar/legion/daemon/internal/core/daemon"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// An owed task's obligation deadline is a persisted point, not an in-memory timer: its work point
// is a core_point row of the outbox, which the lane runs once, at the delivery bound and not
// before, and which a runner built again finds as it stood. The old per-issue deadline left no
// row for a restarted runner to find, so the work point never fired.
func TestTheOwedTasksWorkPointSurvivesRunnerRestart(t *testing.T) {
	t.Parallel()
	r, report := planned(t)
	r.apply(report.Key, workflow.NewReport(0, report))

	if n := r.count(`select count(*) from outbox where kind = 'core_point' and project = 'LEGION' and payload->>'point' = 'work'`); n != 1 {
		t.Fatalf("persisted work points after the report = %d, want the owed task's one", n)
	}

	// The deliver bound is 120s (daemon.DefaultLimits.WorkDeliver); the report applied at the epoch.
	r.clock.Advance(119 * time.Second)
	if n, err := r.daemon().Sweep(t.Context()); err != nil || n != 0 {
		t.Fatalf("before the delivery bound, Sweep = %d, %v; want 0, nil", n, err)
	}
	r.clock.Advance(time.Second)
	if n, err := r.daemon().Sweep(t.Context()); err != nil || n != 1 {
		t.Fatalf("at the delivery bound, after a restart, Sweep = %d, %v; want 1, nil", n, err)
	}
	if n, err := r.daemon().Sweep(t.Context()); err != nil || n != 0 {
		t.Fatalf("after the work point was delivered, Sweep = %d, %v; want 0, nil", n, err)
	}
	if n := r.count(`select count(*) from outbox where kind = 'core_point' and project = 'LEGION' and payload->>'point' = 'work'`); n != 0 {
		t.Fatalf("persisted work points after delivery = %d, want none", n)
	}
}

// Closing an obligation before its work point cancels its deadlines, including
// after the runner is reconstructed.
func TestDeliveryBeforeTheWorkPointCancelsEveryPoint(t *testing.T) {
	t.Parallel()
	r, report := planned(t)
	first := r.apply(report.Key, workflow.NewReport(0, report))
	var owed core.EffectID
	for _, effect := range workflowEffects(first.Effects) {
		if effect.Kind == workflow.EffectOweTask {
			owed = effect.ID
		}
	}
	if owed == 0 {
		t.Fatal("the report did not owe a task")
	}
	if n := r.count(`select count(*) from outbox where kind = 'core_point' and payload->>'core' = $1 and issue = $2`, "workflow", issueKey); n != 3 {
		t.Fatalf("the owed task has %d persisted points before delivery, want 3", n)
	}
	r.apply("delivered", workflow.NewDelivered(0, owed))
	if n := r.count(`select count(*) from outbox where kind = 'core_point' and payload->>'core' = $1 and issue = $2`, "workflow", issueKey); n != 0 {
		t.Fatalf("the delivered task has %d persisted points, want none", n)
	}
	r.clock.Advance(2 * time.Hour)
	if n, err := r.daemon().Sweep(t.Context()); err != nil || n != 0 {
		t.Fatalf("after delivery and restart, Sweep = %d, %v; want 0, nil", n, err)
	}
}

// An episode's actual start error survives until that exact obligation ends.
// Ending it must not erase another generation, issue or episode's evidence.
func TestEndingAnObligationClearsOnlyItsOwnStartFailure(t *testing.T) {
	t.Parallel()
	r, report := planned(t)
	r.apply(report.Key, workflow.NewReport(0, report))
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `insert into core_start_errors (project, issue, generation, owed_effect, last_error)
			values ('LEGION',$1,7,1,'this failure'), ('LEGION',$1,6,1,'older generation'),
			       ('LEGION',$1,7,2,'another episode'), ('LEGION','LEGION-209',7,1,'another issue')`, issueKey)
		return err
	})
	r.apply("delivered", workflow.NewDelivered(0, 1))
	if n := r.count(`select count(*) from core_start_errors where project = 'LEGION' and issue = $1 and generation = 7 and owed_effect = 1`, issueKey); n != 0 {
		t.Errorf("ended obligation's start failures = %d, want 0", n)
	}
	if n := r.count(`select count(*) from core_start_errors`); n != 3 {
		t.Errorf("other obligations' start failures = %d, want 3", n)
	}
}

// A core_point row due in the past, as the outbox holds a point that came due while no lane ran it,
// runs once its lane lists it (outboxPoints, as the outbox runs it): the work point's event applies
// at the runner's time, the obligation's owner is told once, and the row is gone. A second row of
// the same point, as one run again after its lease lapsed mid-apply, applies nothing more: the key
// point:<project>:<kind>:<episode>:<point>:<subject>, which names the obligation and the point, is
// spent.
func TestAPointRowDueInThePastTellsTheOwnerOnce(t *testing.T) {
	t.Parallel()
	r, report := planned(t)
	id, _ := opened(r, report)
	work := r.holding(id).point(t, composed.PointWork)
	point := record.CorePoint{Core: workflowcore.Name, Project: rigProject, ID: int64(work.ID), Due: int64(work.Due),
		Obligation: refOf(id), Point: string(composed.PointWork)}
	r.queuePoint(point, wall(work.Due))
	at := work.Due + limits.Runner
	r.clock.Set(wall(at))
	runner := r.runner()
	if n, err := r.outboxPoints(runner, rigProject, wall(at)); n != 1 || err != nil {
		t.Fatalf("the lane r after the work point applied %d points, %v; want the work point's", n, err)
	}
	if err := r.pointApplied(work, at, composed.OwnerNotice); err != nil {
		t.Fatal(err)
	}
	if queued := r.acts(id); queued != (acts{owner: 1}) {
		t.Fatalf("the acts queued are %+v; want the owner told once", queued)
	}
	if left := r.count(`select count(*) from outbox where kind = 'core_point' and issue = $1 and (payload->>'id')::bigint = $2`, issueKey, work.ID); left != 0 {
		t.Fatalf("core_point rows of the work point after its run = %d, want none", left)
	}
	r.queuePoint(point, wall(work.Due))
	if n, err := r.outboxPoints(runner, rigProject, wall(at+limits.Runner)); n != 0 || err != nil {
		t.Fatalf("the lane's run of the point's second row applied %d points, %v; want none", n, err)
	}
	if queued := r.acts(id); queued != (acts{owner: 1}) {
		t.Fatalf("after the second row the acts queued are %+v; want the owner told once", queued)
	}
}

// limits are the allowances the production composed step runs under (workflowcore's
// stepWorkflow): the runner allowance r is limits.Runner, send to turn n is limits.Turn.
var limits = composed.DefaultLimits()

// outboxLease is the lease the outbox's lanes claim a row under (internal/daemon/outbox.go,
// outboxLease): a row a stopped daemon claimed is claimed again once its lease lapses.
const outboxLease = 30 * time.Second

// What a check of TestRunnerKeepsObligations found lost; each control names the one it must find.
var (
	errObligationMoved = errors.New("the obligation's entry, deadline or points changed")
	errEffectDropped   = errors.New("the kept effect of the owed task is gone or changed")
	errStartDropped    = errors.New("the queued start that carries the owed task is gone or changed")
	errNotOnce         = errors.New("the event did not apply exactly once")
	errPointMissed     = errors.New("a point that passed while the runner was down was not delivered at the restart")
	errNotOwned        = errors.New("the restarted runner does not hold the obligation's issue")
	errResultLate      = errors.New("the result applied at another runner time than the end of its stage")
	errRepeatActed     = errors.New("the receiver acted on a repeated effect")
	errSourceTime      = errors.New("the store does not keep the event's own source time")
	errActDropped      = errors.New("the queued act of a point is gone or changed across the restart")
)

// rigProject is the project of the rig's issue (rig_test.go: the issue and the engine's Project).
const rigProject = "LEGION"

type workflowRunner = corerun.Runner[composed.WorkflowState, composed.WorkflowEvent, composed.WorkflowEffect]

// runnerFault is a test-local runner changed to lose what the real runner keeps.
type runnerFault struct {
	// lose is the write of a runner that loses what the real one keeps, run where the case's runner
	// would lose it: once the store refused a commit, or as the daemon starts again.
	lose func(*rig)
	// resume is the clock the daemon started again reads, its runner's and its outbox's, nil for
	// the rig's.
	resume func(*rig) corerun.Clock
	// project is the project whose issues the daemon started again restarts and whose core_point
	// rows its outbox runs, "" for the rig's.
	project string
	// change, if set, changes the production adapter of each runner the case builds (built), from
	// its first on.
	change func(*rig, *changedCore)
	// resultLate: the runner holds a result that came back until r after the obligation's
	// alert point, and applies it then.
	resultLate bool
	// sweepClock, if set, is the clock the boot's outbox and runner read in place of the rig's.
	sweepClock func(*rig) corerun.Clock
}

// rigDaemon is a daemon of the rig's database as a case starts it: the runner it builds, the
// project whose issues it restarts and whose core_point rows its outbox runs, as the daemon's own
// does (internal/daemon's workflowRuntime.restartCore and ownsCoreSubject, record.Store.DueRows'
// project scope), and the one clock its runner and its outbox read (workflowRuntime.newOutbox).
type rigDaemon struct {
	*workflowRunner
	r       *rig
	project string
	clock   corerun.Clock
}

// Sweep is the daemon's outbox running the core_point rows of its project due at its clock's now,
// as the core-point lanes run them (outboxPoints): it answers how many points it applied.
func (d *rigDaemon) Sweep(context.Context) (int, error) {
	return d.r.outboxPoints(d.workflowRunner, d.project, d.clock.Now())
}

// daemonOf is the daemon of project that runs runner on clock.
func (r *rig) daemonOf(runner *workflowRunner, project string, clock corerun.Clock) *rigDaemon {
	return &rigDaemon{workflowRunner: runner.WithClock(clock), r: r, project: project, clock: clock}
}

// daemon is the daemon of the rig's project on a new runner (rig.runner) and the rig's clock.
func (r *rig) daemon() *rigDaemon {
	return r.daemonOf(r.runner(), rigProject, r.clock)
}

type runnerControl struct {
	name   string
	fault  runnerFault
	caught error
}

// TestRunnerKeepsObligations shows each clause of R8's runner contract (dispatch://INFRA-6532/spec,
// R8 and R10) on the production composed runner (workflowcore.Runner over a new store and engine)
// at the largest delays the default allowances permit: each point event r after its point, a
// result n after its send, and a start's result at the end of its stage, s/2 after its send. The
// obligation is the one the planner's report opens, the implementer's owed task.
//
//   - Accepted event: a point event keeps its source time, its point, beside its runner time, the
//     nearest path of this runner to "stores each input event with its source time"
//     (sourceTimeKept says what it does not show); and each event below applies once.
//   - Commit: a refused commit of the work point's event, of a report and of the alert and
//     outage points' events each changes nothing and applies once on retry, and so does a store
//     that refuses commits for a time.
//   - Effect result: a restart between an effect and its result, for the owed task's start and for
//     each act of the table, keeps the effect, repeats it under its identity and applies its result
//     once; the receiver of a repeated start's result ignores it; and a start's result at the end
//     of its stage keeps the obligation until it comes and ends it once.
//   - Recovery and downtime: downtime across each point, across all three before one boot, and
//     across a point whose boot's restart the store refuses each deliver the late point events at
//     the restart's runner time.
//
// Each case is a check that answers an error; each control is a runner changed to lose what the
// real one keeps, which the same check must catch for the reason it names. Each daemon restarts
// the rig project's issues and runs that project's core_point rows, as the daemon's own does
// (rigDaemon), and the test runs its outbox's due points (rigDaemon.Sweep, as the outbox's lanes
// run them) at each boot, the outbox's first sweep, and after each point. It runs no daemon and
// starts no session, so it shows no turn n after its send, and a repeated start reaches the
// composed core's apply of its result, not the outbox's start or the supervisor (internal/daemon).
func TestRunnerKeepsObligations(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name     string
		check    func(*rig, workflow.Report, *runnerFault) error
		controls []runnerControl
	}{
		{"a refused commit keeps the obligation", refusedCommitKeeps, []runnerControl{
			{"the point is taken outside the refused commit",
				runnerFault{lose: losing(`delete from outbox where kind = 'core_point' and payload->>'point' = 'work'`)}, errObligationMoved},
		}},
		{"a restart between an effect and its result keeps the obligation", restartKeepsUnknownEffect, []runnerControl{
			{"the restart drops the kept effect whose result is unknown",
				runnerFault{lose: losing(`delete from core_effects where core = 'workflow'`)}, errEffectDropped},
			{"the restart drops the queued start whose result is unknown",
				runnerFault{lose: losing(`delete from outbox where kind = 'supervise' and payload->>'owedEffect' is not null`)}, errStartDropped},
		}},
		{"downtime across a point keeps the obligation", downtimeKeeps, []runnerControl{
			{"the restart loses the points", runnerFault{lose: losing(`delete from outbox where kind = 'core_point'`)}, errPointMissed},
			{"the restart does not count the downtime", runnerFault{resume: resumeAtLastApply}, errPointMissed},
			{"the restarted daemon is another project's", runnerFault{project: "OTHER"}, errNotOwned},
		}},
		{"a start at the end of its stage keeps the obligation", startAtTheEndOfItsStage, []runnerControl{
			{"the runner drops the start's result", runnerFault{change: dropsResults}, errNotOnce},
			{"the runner applies the start's result past its alert point", runnerFault{resultLate: true}, errResultLate},
		}},
		{"a receiver ignores a repeated effect", repeatIgnoredByItsReceiver, []runnerControl{
			{"the receiver acts on the repeat", runnerFault{change: actsOnRepeats}, errRepeatActed},
		}},
		{"a point event keeps its source time beside its runner time", sourceTimeKept, []runnerControl{
			{"the runner stores the runner time as the source time", runnerFault{change: asksPointsAtRunnerTime}, errSourceTime},
		}},
		{"a store that refuses commits for a time keeps the obligation", refusedForATime, []runnerControl{
			{"the runner's retry takes the point outside the refused commit", runnerFault{change: takesPointsOutside(1)}, errObligationMoved},
		}},
		{"a refused commit of a report keeps the obligation", refusedReport, []runnerControl{
			{"the report's settle of the owed task is taken outside the refused commit", runnerFault{change: settlesReportsOutside}, errEffectDropped},
		}},
		{"a refused commit of the alert point's event keeps the obligation", refusedPoint(composed.PointAlert), []runnerControl{
			{"the point is taken outside the refused commit", runnerFault{change: takesPointsOutside(0)}, errObligationMoved},
		}},
		{"a refused commit of the outage point's event keeps the obligation", refusedPoint(composed.PointOutage), []runnerControl{
			{"the point is taken outside the refused commit", runnerFault{change: takesPointsOutside(0)}, errObligationMoved},
		}},
		{"a restart between a table effect and its result keeps the obligation", restartBetweenActAndResult, []runnerControl{
			{"the restart drops the queued table effect", runnerFault{change: dropsActsAtRestart}, errActDropped},
		}},
		{"one downtime across every point keeps the obligation", downtimeAcrossEveryPoint, []runnerControl{
			{"the boot delivers only the first due point", runnerFault{change: deliversOnlyTheFirstPoint}, errPointMissed},
		}},
		{"downtime counts as time when the boot's restart is refused", downtimeCountsWhenTheRestartIsRefused, []runnerControl{
			{"the sweep reads only the project's stored time", runnerFault{sweepClock: resumeAtLastApply}, errPointMissed},
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			t.Run("the runner", func(t *testing.T) {
				t.Parallel()
				r, report := planned(t)
				if err := c.check(r, report, nil); err != nil {
					t.Fatal(err)
				}
			})
			for _, control := range c.controls {
				t.Run("control: "+control.name, func(t *testing.T) {
					t.Parallel()
					r, report := planned(t)
					err := c.check(r, report, &control.fault)
					if !errors.Is(err, control.caught) {
						t.Fatalf("the check of the changed runner answered %v; want the error %q", err, control.caught)
					}
					t.Logf("the check caught the changed runner: %v", err)
				})
			}
		})
	}
}

// refusedCommitKeeps is the refused commit: the work point's event, r after the work point, whose
// commit the store refuses once the whole apply ran. The refused commit changes nothing of the
// obligation, and the lane's retry of the point's row, due on the outbox's own backoff after the
// failed run (fault.Backoff, decision D8 of INFRA-3570's plan for the runner's due times), applies
// the event once, at its own runner time: the core's step, then the owner told. f.lose runs once
// the store refused the commit.
func refusedCommitKeeps(r *rig, report workflow.Report, f *runnerFault) error {
	id, _ := opened(r, report)
	runner := r.daemon()
	before := r.holding(id)
	work := before.point(r.t, composed.PointWork)
	at := work.Due + limits.Runner
	r.clock.Set(wall(at))
	accept := r.refuseCommits("%")
	n, err := runner.Sweep(r.t.Context())
	accept()
	if n != 0 || err == nil || !strings.Contains(err.Error(), "the store refuses this commit") {
		return fmt.Errorf("%w: the sweep whose commit the store refused answered %d, %v; want 0 and the refusal", errNotOnce, n, err)
	}
	r.t.Logf("the sweep r after the work point, its commit refused: %v", err)
	if f != nil && f.lose != nil {
		f.lose(r)
	}
	if err := r.holding(id).same(before); err != nil {
		return fmt.Errorf("after the refused commit: %w", err)
	}
	if spent, queued := r.count(`select count(*) from core_events where core = $1 and subject = $2 and key = $3`,
		workflowcore.Name, issueKey, work.key()), r.acts(id); spent != 0 || queued != (acts{}) {
		return fmt.Errorf("%w: after the refused commit the point's key is spent %d times and the acts queued are %+v; want none",
			errNotOnce, spent, queued)
	}
	retry := at + core.Time(fault.Backoff(0).Milliseconds())
	r.clock.Set(wall(retry))
	if n, err := runner.Sweep(r.t.Context()); n != 1 || err != nil {
		return fmt.Errorf("%w: the retry delivered %d, %v; want the work point", errNotOnce, n, err)
	}
	if err := r.holding(id).acted(before, composed.PointWork); err != nil {
		return fmt.Errorf("after the retry: %w", err)
	}
	if err := r.pointApplied(work, retry, composed.OwnerNotice); err != nil {
		return fmt.Errorf("%w: %w", errNotOnce, err)
	}
	if n, err := runner.Sweep(r.t.Context()); n != 0 || err != nil {
		return fmt.Errorf("%w: a sweep after the retry delivered %d, %v; want none", errNotOnce, n, err)
	}
	if queued := r.acts(id); queued != (acts{owner: 1}) {
		return fmt.Errorf("%w: the acts queued are %+v; want the owner told once", errNotOnce, queued)
	}
	return nil
}

// restartKeepsUnknownEffect is the restart between an effect and its result. The report's owed task
// is carried to the outbox as a start naming its owe effect, and kept until a result names it; the
// outbox's lane claims the start, sends it, and the daemon stops before the result comes back.
// Started again r later, the runner still holds the obligation, the kept effect and the queued
// start. Once the stopped daemon's lease lapses the lane claims the same start again: the effect
// repeated under its identity. Its result, n after that send, ends the obligation once, and the
// same result again changes nothing. f.lose runs and f.resume is read as the daemon starts again.
func restartKeepsUnknownEffect(r *rig, report workflow.Report, f *runnerFault) error {
	id, at := opened(r, report)
	owed := core.EffectID(id.Episode)
	before := r.holding(id)
	if len(before.starts) != 1 || !slices.ContainsFunc(before.kept, func(k keptEffect) bool {
		return k.ID == owed && k.Kind == string(workflow.EffectOweTask)
	}) {
		r.t.Fatalf("the report queued the starts %+v and kept %+v; want the owed task's one start and its kept effect %d", before.starts, before.kept, owed)
	}
	start := before.starts[0]
	sent := decodeStart(r.t, []byte(start.Payload))
	if sent.OwedEffect != id.Episode || sent.Obligation == nil || *sent.Obligation != refOf(id) {
		r.t.Fatalf("the start names owed effect %d and obligation %+v; want %d and %+v", sent.OwedEffect, sent.Obligation, owed, refOf(id))
	}
	r.sent(start, wall(at))

	r.clock.Set(wall(at + limits.Runner))
	runner := r.started(f)
	if err := r.holding(id).same(before); err != nil {
		return fmt.Errorf("across the restart: %w", err)
	}
	if n, err := r.boot(runner, 1); n != 0 || err != nil {
		return fmt.Errorf("the boot delivered %d, %v; want nothing due", n, err)
	}
	if err := r.holding(id).same(before); err != nil {
		return fmt.Errorf("after the boot: %w", err)
	}

	repeat := at + core.Time(outboxLease.Milliseconds())
	r.clock.Set(wall(repeat))
	again, claimed := r.claim(start.ID, wall(repeat))
	if !claimed {
		return fmt.Errorf("%w: the lane could not claim start %d again once the stopped daemon's lease lapsed", errStartDropped, start.ID)
	}
	if resent := decodeStart(r.t, again.Payload); !reflect.DeepEqual(resent, sent) {
		return fmt.Errorf("%w: the repeat sends %+v; the first send was %+v", errStartDropped, resent, sent)
	}

	r.clock.Set(wall(repeat + limits.Turn))
	result, err := runner.Apply(r.t.Context(), issueKey, workflowcore.DeliveredKey(owed), workflowcore.Event(issueKey, workflow.NewDelivered(0, owed)))
	if err != nil || result.Repeat || !result.Spent {
		return fmt.Errorf("%w: the result applied %+v, %v; want a first apply that spends its key", errNotOnce, result, err)
	}
	ended := r.holding(id)
	if ended.open || len(ended.points) != 0 || len(ended.live) != 0 || slices.ContainsFunc(ended.kept, func(k keptEffect) bool { return k.ID == owed }) {
		return fmt.Errorf("%w: after its result the store holds entry %+v (open %t), points %+v, live rows %+v and kept %+v; want the obligation ended",
			errNotOnce, ended.entry, ended.open, ended.points, ended.live, ended.kept)
	}
	table := r.table()

	r.clock.Set(wall(repeat + limits.Turn + limits.Runner))
	repeated, err := runner.Apply(r.t.Context(), issueKey, workflowcore.DeliveredKey(owed), workflowcore.Event(issueKey, workflow.NewDelivered(0, owed)))
	if err != nil || !repeated.Repeat || repeated.At != result.At {
		return fmt.Errorf("%w: the repeated result applied %+v, %v; want the first apply's answer, a repeat", errNotOnce, repeated, err)
	}
	if err := r.holding(id).same(ended); err != nil {
		return fmt.Errorf("%w: the repeated result changed the store: %w", errNotOnce, err)
	}
	if after := r.table(); !reflect.DeepEqual(after, table) {
		return fmt.Errorf("%w: the repeated result changed the issue's table from %+v to %+v", errNotOnce, table, after)
	}
	return nil
}

// downtimeKeeps is downtime across each point in turn: the runner, up until r before the point and
// finding nothing due, is down across it and started again r after it, or 1 ms before the next
// point where that comes sooner (soleSweep: the alert point is r before the outage point). The
// boot's sweep delivers that point's event at the restart, at the restart's runner time, and the
// step acts on it (at the work point the core's step, then the owner told; the issue alerted; the
// outage item joined, by the deadline), while the obligation keeps its identity, points and deadline
// and nothing else is lost. f.lose runs and f.resume is read as the daemon starts again.
func downtimeKeeps(r *rig, report workflow.Report, f *runnerFault) error {
	id, _ := opened(r, report)
	was := r.holding(id)
	points := was.points
	if len(points) != 3 || points[0].Due != was.entry.WorkPoint || points[1].Due != was.entry.AlertPoint ||
		points[2].Due != was.entry.OutagePoint {
		r.t.Fatalf("the obligation %+v has the points %+v; want its work, alert and outage points", was.entry, points)
	}
	runner := r.daemon()
	var want acts
	for i, p := range points {
		r.clock.Set(wall(p.Due - limits.Runner))
		if n, err := runner.Sweep(r.t.Context()); n != 0 || err != nil {
			return fmt.Errorf("r before the %s point the sweep delivered %d, %v; want nothing due", p.Point, n, err)
		}
		restart := soleSweep(points, i)
		r.clock.Set(wall(restart))
		runner = r.started(f)
		n, err := r.boot(runner, i+1)
		if err != nil {
			return fmt.Errorf("the boot r after the %s point: %w", p.Point, err)
		}
		if n != 1 {
			return fmt.Errorf("%w: the boot r after the %s point delivered %d events; want that point's", errPointMissed, p.Point, n)
		}
		if err := r.pointApplied(p, restart, pointActs[p.Point]); err != nil {
			return fmt.Errorf("%w: %w", errPointMissed, err)
		}
		now := r.holding(id)
		if err := now.acted(was, composed.Point(p.Point)); err != nil {
			return fmt.Errorf("after the %s point: %w", p.Point, err)
		}
		if restart > now.entry.Deadline {
			return fmt.Errorf("the %s point's event applied at %d, after the deadline %d", p.Point, restart, now.entry.Deadline)
		}
		switch composed.Point(p.Point) {
		case composed.PointWork:
			want.owner++
		case composed.PointAlert:
			want.alert++
		case composed.PointOutage:
			want.outage++
		}
		if queued := r.acts(id); queued != want {
			return fmt.Errorf("%w: after the %s point the acts queued are %+v; want %+v", errNotOnce, p.Point, queued, want)
		}
		if n, err := runner.Sweep(r.t.Context()); n != 0 || err != nil {
			return fmt.Errorf("%w: a second sweep after the %s point delivered %d, %v; want none", errNotOnce, p.Point, n, err)
		}
		was = now
	}
	return nil
}

// pointActs is the act of the table at each point's event: the owner told at the work point (after
// the core's step), the issue alerted, the outage item joined.
var pointActs = map[string]composed.TableEffectKind{
	string(composed.PointWork):   composed.OwnerNotice,
	string(composed.PointAlert):  composed.IssueAlert,
	string(composed.PointOutage): composed.OutageJoin,
}

// opened applies the planner's report at the rig clock's now and answers the obligation it opens,
// the implementer's owed task, whose episode is its owe effect's id, and the runner time of the
// apply.
func opened(r *rig, report workflow.Report) (composed.ID, core.Time) {
	r.t.Helper()
	return openedBy(r, r.daemon(), report)
}

// openedBy is opened, the report applied by runner.
func openedBy(r *rig, runner *rigDaemon, report workflow.Report) (composed.ID, core.Time) {
	r.t.Helper()
	result, err := runner.Apply(r.t.Context(), issueKey, report.Key, workflowcore.Event(issueKey, workflow.NewReport(0, report)))
	if err != nil {
		r.t.Fatalf("apply %s: %v", report.Key, err)
	}
	for _, f := range workflowEffects(result.Effects) {
		if f.Kind != workflow.EffectOweTask {
			continue
		}
		id := composed.ID{Kind: workflow.ObligationStep, Subject: issueKey + "/default/2/implementer/1", Episode: int64(f.ID)}
		if h := r.holding(id); !h.open || h.entry.Created != result.At {
			r.t.Fatalf("the report's obligation %+v is open %t with entry %+v; want it created at the apply's runner time %d", id, h.open, h.entry, result.At)
		}
		return id, result.At
	}
	r.t.Fatalf("the planner's report owed no task: %+v", result.Effects)
	return composed.ID{}, 0
}

// started is the daemon started again at the rig clock's now: a new store, engine and adapter
// (rig.adapter) and a new runner of them (built), of the rig's project. f, if set, is a daemon that
// loses at its restart what the real one keeps.
func (r *rig) started(f *runnerFault) *rigDaemon {
	r.t.Helper()
	var clock corerun.Clock = r.clock
	project := rigProject
	if f != nil && f.lose != nil {
		f.lose(r)
	}
	if f != nil && f.resume != nil {
		clock = f.resume(r)
	}
	if f != nil && f.project != "" {
		project = f.project
	}
	return r.built(f, clock, project)
}

// subjects is each subject of d's runner that is an issue of d's project, the subjects d's boot
// restarts (internal/daemon's workflowRuntime.restartCore and ownsCoreSubject).
func (d *rigDaemon) subjects(ctx context.Context) ([]string, error) {
	subjects, err := d.Subjects(ctx)
	return slices.DeleteFunc(subjects, func(subject string) bool { return !claim.KeyOfProject(d.project, subject) }), err
}

// boot is the boot of a daemon started again: the core's restart applied to each subject of its
// project the runner holds, under the boot's key (internal/daemon/workflow.go, restartCore and
// bootFact), then its outbox's first sweep, which runs every core_point row of its project that
// came due while it was down (corerun/doc.go, guarantee 3). It answers how many points that
// sweep applied.
func (r *rig) boot(d *rigDaemon, n int) (int, error) {
	subjects, err := d.subjects(r.t.Context())
	if err != nil {
		return 0, err
	}
	if !slices.Contains(subjects, issueKey) {
		return 0, fmt.Errorf("%w: it holds the subjects %v, not %s", errNotOwned, subjects, issueKey)
	}
	key := fmt.Sprintf("boot:LEGION:%d", n)
	for _, subject := range subjects {
		if _, err := d.Apply(r.t.Context(), subject, key, workflowcore.Event(subject, workflow.NewRestart(0))); err != nil {
			return 0, fmt.Errorf("apply the restart to %s: %w", subject, err)
		}
	}
	return d.Sweep(r.t.Context())
}

// claim is the outbox lane's claim of row id at now, the send of what it holds (record.Store.ClaimRow,
// under the lanes' lease).
func (r *rig) claim(id int64, now time.Time) (record.OutboxRow, bool) {
	r.t.Helper()
	var row record.OutboxRow
	var claimed bool
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		var err error
		row, claimed, err = record.NewStore().ClaimRow(ctx, tx, id, now, outboxLease)
		return err
	})
	return row, claimed
}

// outboxPoints runs the core_point rows of project due at now as the outbox's core-point lanes run
// them (internal/daemon's outbox: drain, runRow and settle): each row it lists due
// (record.Store.DueRows) it claims under the lanes' lease (ClaimRow), hands to runner as the
// executor does (workflowcore.PointOf, corerun.Runner.DeliverPoint), and finishes
// (FinishLeasedOutbox), or, where the delivery failed, returns to the outbox on its backoff
// (RetryOutbox, fault.Backoff). It lists again until a list finds no row it can claim, and answers
// how many points it applied and the first failure.
func (r *rig) outboxPoints(runner *workflowRunner, project string, now time.Time) (int, error) {
	r.t.Helper()
	records := record.NewStore()
	applied := 0
	var first error
	for {
		var listed []record.OutboxRow
		r.write(func(ctx context.Context, tx pgx.Tx) error {
			var err error
			listed, err = records.DueRows(ctx, tx, project, "", []record.OutboxKind{record.OutboxKindCorePoint}, now)
			return err
		})
		ran := false
		for _, due := range listed {
			row, claimed := r.claim(due.ID, now)
			if !claimed {
				continue
			}
			ran = true
			delivered, err := r.deliverPointRow(runner, row)
			if err != nil {
				if first == nil {
					first = err
				}
				r.write(func(ctx context.Context, tx pgx.Tx) error {
					return records.RetryOutbox(ctx, tx, row.ID, row.LeaseToken, now.Add(fault.Backoff(row.Attempts)), err.Error(), nil)
				})
				continue
			}
			if delivered {
				applied++
			}
			// A finish that finds the row gone or held by another lease finishes nothing, as the
			// outbox's settle logs it (record.ErrOutboxLeaseLost).
			if err := r.finish(row); err != nil && !errors.Is(err, record.ErrOutboxLeaseLost) {
				r.t.Fatalf("finish the core_point row %d: %v", row.ID, err)
			}
		}
		if !ran {
			return applied, first
		}
	}
}

// deliverPointRow is the outbox's executor of a core_point row (internal/daemon's
// workflowRuntime.deliverCorePoint): the point the row carries, handed to runner.
func (r *rig) deliverPointRow(runner *workflowRunner, row record.OutboxRow) (bool, error) {
	r.t.Helper()
	payload, err := record.DecodeOutboxPayload(row)
	if err != nil {
		return false, err
	}
	carried, ok := payload.(record.CorePoint)
	if !ok {
		r.t.Fatalf("the core_point row %d carries a %T", row.ID, payload)
	}
	point, err := workflowcore.PointOf(row.Issue, carried)
	if err != nil {
		return false, err
	}
	return runner.DeliverPoint(r.t.Context(), point)
}

// queuePoint queues a core_point row of the rig's issue carrying point, due at at.
func (r *rig) queuePoint(point record.CorePoint, at time.Time) {
	r.t.Helper()
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		row, err := record.NewOutboxRow(issueKey, point, at)
		if err != nil {
			return err
		}
		return record.NewStore().Enqueue(ctx, tx, row)
	})
}

// refuseCommits has the store refuse at COMMIT each transaction that spends a key matching keys (a
// LIKE pattern): a deferred constraint trigger on core_events, whose insert is an apply's last
// write, so the whole apply runs and the server then answers its commit with an error. accept drops
// the trigger.
func (r *rig) refuseCommits(keys string) (accept func()) {
	r.t.Helper()
	exec := func(statement string) {
		r.t.Helper()
		if _, err := r.pool.Exec(r.t.Context(), statement); err != nil {
			r.t.Fatalf("%s: %v", statement, err)
		}
	}
	exec(`create or replace function refuse_commit() returns trigger language plpgsql as $$
		begin raise exception 'the store refuses this commit'; end $$`)
	exec(`create constraint trigger refuse_commit after insert on core_events
		deferrable initially deferred for each row when (new.key like '` + strings.ReplaceAll(keys, "'", "''") + `')
		execute function refuse_commit()`)
	return func() { exec(`drop trigger refuse_commit on core_events`) }
}

// pointApplied answers an error unless p's event applied once, at runner time at, under the key the
// sweep spends for it, and the effects of that apply are the table's act alone.
func (r *rig) pointApplied(p obligationPoint, at core.Time, act composed.TableEffectKind) error {
	r.t.Helper()
	applied := collect[struct {
		At      core.Time
		Effects []byte
	}](r, `select at, effects from core_events where core = $1 and subject = $2 and key = $3`, workflowcore.Name, issueKey, p.key())
	if len(applied) != 1 || applied[0].At != at {
		return fmt.Errorf("the %s point's event applied %d times under %s, at %+v; want once, at %d", p.Point, len(applied), p.key(), applied, at)
	}
	var effects []composed.WorkflowEffect
	if err := json.Unmarshal(applied[0].Effects, &effects); err != nil {
		r.t.Fatal(err)
	}
	if len(effects) != 1 || effects[0].Part != composed.PartTable || effects[0].Table.Kind != act {
		return fmt.Errorf("the %s point's apply emitted %+v; want its %s alone", p.Point, effects, act)
	}
	return nil
}

// acts counts the table's acts on one obligation the outbox holds: owner notices, alerts and
// outage joins naming it.
type acts struct{ owner, alert, outage int }

func (r *rig) acts(id composed.ID) acts {
	r.t.Helper()
	ref := refOf(id)
	names := func(o *record.ObligationRef) bool { return o != nil && *o == ref }
	var a acts
	for _, n := range payloads[record.Notice](r, record.OutboxKindNotice) {
		if n.Kind == record.CoreObligationOwnerNotice && names(n.Obligation) {
			a.owner++
		}
	}
	for _, n := range payloads[record.ControllerNotice](r, record.OutboxKindControllerNotice) {
		if n.Kind == record.CoreObligationAlertNotice && names(n.Obligation) {
			a.alert++
		}
	}
	for _, o := range payloads[record.CoreOutage](r, record.OutboxKindCoreOutage) {
		if o.Action == "join" && names(o.Obligation) {
			a.outage++
		}
	}
	return a
}

// obligationPoint is one point of an obligation as its core_point row holds it: the id of the
// effect that asked it, its due time, which point it is, and the obligation (Kind, Subject,
// Episode).
type obligationPoint struct {
	ID      core.EffectID
	Due     core.Time
	Point   string
	Kind    string
	Subject string
	Episode int64
}

// key is the key the runner applies p's event under (corerun.Runner.DeliverPoint, pointKey).
func (p obligationPoint) key() string {
	return pointKey(rigProject, composed.ID{Kind: p.Kind, Subject: p.Subject, Episode: p.Episode}, composed.Point(p.Point))
}

// pointKey is the key the runner applies the event of point p of obligation id of project under
// (corerun.Runner.DeliverPoint): it names the obligation and the point, never the effect that asked
// it, whose id another issue's table mints too.
func pointKey(project string, id composed.ID, p composed.Point) string {
	return fmt.Sprintf("point:%s:%s:%d:%s:%s", project, id.Kind, id.Episode, p, id.Subject)
}

// soleSweep is the latest runner time inside the runner's allowance after points[i] at which it alone
// of points is due: r after it, or 1 ms before the next point where that comes sooner. The alert
// point is r before the outage point (INFRA-6532 R7, version of 2026-12-19: the deadline minus 2r
// and minus r), so r after the alert point the outage point is due as well.
func soleSweep(points []obligationPoint, i int) core.Time {
	at := points[i].Due + limits.Runner
	if i+1 < len(points) && points[i+1].Due <= at {
		at = points[i+1].Due - 1
	}
	return at
}

// pointGroups is points split into the runs a sweep r after a run's first point delivers together:
// each point joins the run of the one before it where it is due at most r after that run's first
// point. The alert and outage points, r apart, are one run; the work point is a run of its own.
func pointGroups(points []obligationPoint) [][]obligationPoint {
	var groups [][]obligationPoint
	for _, p := range points {
		if n := len(groups); n > 0 && p.Due-groups[n-1][0].Due <= limits.Runner {
			groups[n-1] = append(groups[n-1], p)
			continue
		}
		groups = append(groups, []obligationPoint{p})
	}
	return groups
}

type liveObligation struct {
	Issue      string
	Generation int64
}

type keptEffect struct {
	ID     core.EffectID
	Kind   string
	Effect string
}

type queuedStart struct {
	ID      int64
	Payload string
}

// holding is what the store holds of one obligation: its table entry, its points (the core_point
// rows of the outbox) and live row, and beside them the issue's kept effects and queued starts.
type holding struct {
	entry  composed.Entry
	open   bool
	points []obligationPoint
	live   []liveObligation
	kept   []keptEffect
	starts []queuedStart
}

func (r *rig) holding(id composed.ID) holding {
	r.t.Helper()
	h := holding{
		points: collect[obligationPoint](r, `select (payload->>'id')::bigint, (payload->>'due')::bigint, payload->>'point',
			payload->'obligation'->>'kind', payload->'obligation'->>'subject', (payload->'obligation'->>'episode')::bigint from outbox
			where kind = 'core_point' and project = 'LEGION' and payload @> jsonb_build_object('core', $1::text,
				'obligation', jsonb_build_object('kind', $2::text, 'subject', $3::text, 'episode', $4::bigint))
			order by 2, 1`, workflowcore.Name, id.Kind, id.Subject, id.Episode),
		live: collect[liveObligation](r, `select issue, generation from core_live_obligations
			where core = $1 and project = 'LEGION' and kind = $2 and subject = $3 and episode = $4`,
			workflowcore.Name, id.Kind, id.Subject, id.Episode),
		kept: collect[keptEffect](r, `select id, kind, effect::text from core_effects where core = $1 and subject = $2 order by id`,
			workflowcore.Name, issueKey),
		starts: collect[queuedStart](r, `select id, payload::text from outbox
			where issue = $1 and kind = 'supervise' and payload->>'op' = 'start' order by id`, issueKey),
	}
	for _, entry := range r.table().Entries {
		if entry.ID == id {
			h.entry, h.open = entry, true
		}
	}
	return h
}

// point is h's point p, which the test's premise needs.
func (h holding) point(t *testing.T, p composed.Point) obligationPoint {
	t.Helper()
	for _, q := range h.points {
		if q.Point == string(p) {
			return q
		}
	}
	t.Fatalf("the obligation has the points %+v; want its %s point", h.points, p)
	return obligationPoint{}
}

// same answers an error naming the first part of h that differs from was.
func (h holding) same(was holding) error {
	if h.open != was.open || h.entry != was.entry || !slices.Equal(h.points, was.points) || !slices.Equal(h.live, was.live) {
		return fmt.Errorf("%w: the store holds entry %+v (open %t), points %+v and live rows %+v; it held %+v (open %t), %+v and %+v",
			errObligationMoved, h.entry, h.open, h.points, h.live, was.entry, was.open, was.points, was.live)
	}
	if !slices.Equal(h.kept, was.kept) {
		return fmt.Errorf("%w: the store keeps %+v; it kept %+v", errEffectDropped, h.kept, was.kept)
	}
	if !slices.Equal(h.starts, was.starts) {
		return fmt.Errorf("%w: the outbox queues %+v; it queued %+v", errStartDropped, h.starts, was.starts)
	}
	return nil
}

// acted answers an error unless h is was after p's act alone (after).
func (h holding) acted(was holding, p composed.Point) error {
	return h.same(was.after(p))
}

// after is h after p's act alone: p's row gone and its act marked on the entry, whose identity,
// owner, creation, points and deadline stay, and all else unchanged.
func (h holding) after(p composed.Point) holding {
	want := h
	want.points = slices.DeleteFunc(slices.Clone(h.points), func(q obligationPoint) bool { return q.Point == string(p) })
	switch p {
	case composed.PointWork:
		want.entry.WorkDue, want.entry.OwnerTold = true, true
	case composed.PointAlert:
		want.entry.Alerted = true
	case composed.PointOutage:
		want.entry.Outage = 1
	}
	return want
}

func collect[T any](r *rig, query string, args ...any) []T {
	r.t.Helper()
	rows, err := r.pool.Query(r.t.Context(), query, args...)
	if err != nil {
		r.t.Fatalf("%s: %v", query, err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowToStructByPos[T])
	if err != nil {
		r.t.Fatalf("%s: %v", query, err)
	}
	return got
}

func decodeStart(t *testing.T, payload []byte) record.SuperviseRequest {
	t.Helper()
	var start record.SuperviseRequest
	if err := json.Unmarshal(payload, &start); err != nil {
		t.Fatal(err)
	}
	return start
}

func refOf(id composed.ID) record.ObligationRef {
	return record.ObligationRef{Kind: id.Kind, Subject: id.Subject, Episode: id.Episode}
}

// losing is the write of a runner fault: statement, committed where the runner loses what it names.
func losing(statement string) func(*rig) {
	return func(r *rig) {
		r.t.Helper()
		if _, err := r.pool.Exec(r.t.Context(), statement); err != nil {
			r.t.Fatalf("%s: %v", statement, err)
		}
	}
}

// resumeAtLastApply is the clock of a runner that does not count its downtime: started again, it
// reads the runner time of the last apply to the issue's table as now.
func resumeAtLastApply(r *rig) corerun.Clock {
	r.t.Helper()
	var last core.Time
	if err := r.pool.QueryRow(r.t.Context(), `select now from core_issue_tables where core = $1 and project = $2 and issue = $3`,
		workflowcore.Name, rigProject, issueKey).Scan(&last); err != nil {
		r.t.Fatal(err)
	}
	return stoppedClock(wall(last))
}

type stoppedClock time.Time

func (c stoppedClock) Now() time.Time { return time.Time(c) }

// wall is runner time t on the clock.
func wall(t core.Time) time.Time { return time.UnixMilli(int64(t)).UTC() }
