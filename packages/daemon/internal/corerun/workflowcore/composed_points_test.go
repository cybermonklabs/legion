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
	"github.com/sjawhar/legion/daemon/internal/record"
)

// An owed task's obligation deadline is a persisted point, not an in-memory timer: a sweep
// delivers its work point once, at the delivery bound and not before, and finds it again after a
// runner restart. This is the composed runner's project-wide point store; the old per-issue
// deadline left no row for a restarted sweep to find, so the work point never fired.
func TestTheOwedTasksWorkPointSurvivesRunnerRestart(t *testing.T) {
	t.Parallel()
	r, report := planned(t)
	r.apply(report.Key, workflow.NewReport(0, report))

	if n := r.count(`select count(*) from core_obligation_points where core = 'workflow' and project = 'LEGION' and point = 'work'`); n != 1 {
		t.Fatalf("persisted work points after the report = %d, want the owed task's one", n)
	}

	// The deliver bound is 120s (daemon.DefaultLimits.WorkDeliver); the report applied at the epoch.
	r.clock.Advance(119 * time.Second)
	if n, err := r.runner().Sweep(t.Context()); err != nil || n != 0 {
		t.Fatalf("before the delivery bound, Sweep = %d, %v; want 0, nil", n, err)
	}
	r.clock.Advance(time.Second)
	if n, err := r.runner().Sweep(t.Context()); err != nil || n != 1 {
		t.Fatalf("at the delivery bound, after a restart, Sweep = %d, %v; want 1, nil", n, err)
	}
	if n, err := r.runner().Sweep(t.Context()); err != nil || n != 0 {
		t.Fatalf("after the work point was delivered, Sweep = %d, %v; want 0, nil", n, err)
	}
	if n := r.count(`select count(*) from core_obligation_points where core = 'workflow' and project = 'LEGION' and point = 'work'`); n != 0 {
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
	if n := r.count(`select count(*) from core_obligation_points where core = $1 and issue = $2`, "workflow", issueKey); n != 3 {
		t.Fatalf("the owed task has %d persisted points before delivery, want 3", n)
	}
	r.apply("delivered", workflow.NewDelivered(0, owed))
	if n := r.count(`select count(*) from core_obligation_points where core = $1 and issue = $2`, "workflow", issueKey); n != 0 {
		t.Fatalf("the delivered task has %d persisted points, want none", n)
	}
	r.clock.Advance(2 * time.Hour)
	if n, err := r.runner().Sweep(t.Context()); err != nil || n != 0 {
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

// limits are the allowances the production composed step runs under (workflowcore's
// stepWorkflowDelivery): the runner allowance r is limits.Runner, send to turn n is limits.Turn.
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
)

// rigProject is the project of the rig's issue (rig_test.go: the issue and the engine's Project).
const rigProject = "LEGION"

type workflowRunner = corerun.Runner[composed.WorkflowDeliveryState, composed.WorkflowDeliveryEvent, composed.WorkflowDeliveryEffect]

// runnerFault is a test-local runner changed to lose what the real runner keeps.
type runnerFault struct {
	// lose is the write of a runner that loses what the real one keeps, run where the case's runner
	// would lose it: once the store refused a commit, or as the daemon starts again.
	lose func(*rig)
	// resume is the clock the runner started again reads, nil for the rig's.
	resume func(*rig) corerun.Clock
	// project is the project whose issues the runner started again owns, "" for the rig's.
	project string
}

// owning is runner owning the issues of project, as the daemon's runner owns its own project's
// (internal/daemon/workflow.go, coreRunner and ownsCoreSubject): every project's daemon shares the
// runner's tables, and each restarts and sweeps only its own issues.
func owning(runner *workflowRunner, project string) *workflowRunner {
	return runner.Owning(func(subject string) bool { return claim.KeyOfProject(project, subject) })
}

type runnerControl struct {
	name   string
	fault  runnerFault
	caught error
}

// TestRunnerKeepsObligations shows v-live-compare's three runner cases of R8's contract on the
// production composed runner (workflowcore.Runner over a new store and engine) at the largest
// delays the default allowances permit: each point event r after its point, and a result n after
// its send. A refused commit, a restart between an effect and its result, and downtime across a
// point each keep the obligation the planner's report opens, the implementer's owed task, and the
// late point event comes at the restart. Each case is a check that answers an error; each control
// is a runner changed to lose what the real one keeps, which the same check must catch. Each runner
// owns the rig project's issues, as the daemon's runner owns its own project's (Owning), and the
// test calls Runner.Sweep at each boot and after each point, as the daemon's sweep does
// (internal/daemon/workflow.go, sweepCore); it runs no daemon. Nor does it show a receiver ignoring
// a repeated effect (the repeat is the outbox row claimed again, not sent), an event's source time
// kept, or a start at the end of its stage: these cases start no session.
func TestRunnerKeepsObligations(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name     string
		check    func(*rig, workflow.Report, *runnerFault) error
		controls []runnerControl
	}{
		{"a refused commit keeps the obligation", refusedCommitKeeps, []runnerControl{
			{"the point is taken outside the refused commit",
				runnerFault{lose: losing(`delete from core_obligation_points where core = 'workflow' and point = 'work'`)}, errObligationMoved},
		}},
		{"a restart between an effect and its result keeps the obligation", restartKeepsUnknownEffect, []runnerControl{
			{"the restart drops the kept effect whose result is unknown",
				runnerFault{lose: losing(`delete from core_effects where core = 'workflow'`)}, errEffectDropped},
			{"the restart drops the queued start whose result is unknown",
				runnerFault{lose: losing(`delete from outbox where kind = 'supervise' and payload->>'owedEffect' is not null`)}, errStartDropped},
		}},
		{"downtime across a point keeps the obligation", downtimeKeeps, []runnerControl{
			{"the restart loses the points", runnerFault{lose: losing(`delete from core_obligation_points where core = 'workflow'`)}, errPointMissed},
			{"the restart does not count the downtime", runnerFault{resume: resumeAtLastApply}, errPointMissed},
			{"the restarted runner owns another project's issues", runnerFault{project: "OTHER"}, errNotOwned},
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
// obligation, and the runner's next sweep, its retry, applies the event once: the core's step, then
// the owner told. f.lose runs once the store refused the commit.
func refusedCommitKeeps(r *rig, report workflow.Report, f *runnerFault) error {
	id, _ := opened(r, report)
	runner := owning(r.runner(), rigProject)
	before := r.holding(id)
	work := before.point(r.t, composed.PointWork)
	at := work.Due + limits.Runner
	r.clock.Set(wall(at))
	accept := r.refuseCommits()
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
	if n, err := runner.Sweep(r.t.Context()); n != 1 || err != nil {
		return fmt.Errorf("%w: the retry delivered %d, %v; want the work point", errNotOnce, n, err)
	}
	if err := r.holding(id).acted(before, composed.PointWork); err != nil {
		return fmt.Errorf("after the retry: %w", err)
	}
	if err := r.pointApplied(work, at, composed.OwnerNotice); err != nil {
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
	// The start waits for the issue's admission slot (SuperviseRequest.NeedsSlot): admitted, the
	// issue's worker runs, as R7's row of a task owed to a running worker has it.
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutSlot(ctx, tx, record.Slot{Issue: issueKey, AdmittedAt: wall(at)})
	})
	if _, claimed := r.claim(start.ID, wall(at)); !claimed {
		r.t.Fatalf("the outbox's lane could not claim start %d at the report's commit", start.ID)
	}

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
	state := r.projectState()

	r.clock.Set(wall(repeat + limits.Turn + limits.Runner))
	repeated, err := runner.Apply(r.t.Context(), issueKey, workflowcore.DeliveredKey(owed), workflowcore.Event(issueKey, workflow.NewDelivered(0, owed)))
	if err != nil || !repeated.Repeat || repeated.At != result.At {
		return fmt.Errorf("%w: the repeated result applied %+v, %v; want the first apply's answer, a repeat", errNotOnce, repeated, err)
	}
	if err := r.holding(id).same(ended); err != nil {
		return fmt.Errorf("%w: the repeated result changed the store: %w", errNotOnce, err)
	}
	if after := r.projectState(); !reflect.DeepEqual(after, state) {
		return fmt.Errorf("%w: the repeated result changed the project state from %+v to %+v", errNotOnce, state, after)
	}
	return nil
}

// downtimeKeeps is downtime across each point in turn: the runner, up until r before the point and
// finding nothing due, is down across it and started again r after it. The boot's sweep delivers
// that point's event at the restart, at the restart's runner time, and the step acts on it (at the
// work point the core's step, then the owner told; the controller told; the outage item joined, by
// the deadline), while the obligation keeps its identity, points and deadline and nothing else is
// lost. f.lose runs and f.resume is read as the daemon starts again.
func downtimeKeeps(r *rig, report workflow.Report, f *runnerFault) error {
	id, _ := opened(r, report)
	was := r.holding(id)
	points := was.points
	if len(points) != 3 || points[0].Due != was.entry.WorkPoint || points[1].Due != was.entry.ControllerPoint ||
		points[2].Due != was.entry.OutagePoint {
		r.t.Fatalf("the obligation %+v has the points %+v; want its work, controller and outage points", was.entry, points)
	}
	runner := owning(r.runner(), rigProject)
	var want acts
	for i, p := range points {
		r.clock.Set(wall(p.Due - limits.Runner))
		if n, err := runner.Sweep(r.t.Context()); n != 0 || err != nil {
			return fmt.Errorf("r before the %s point the sweep delivered %d, %v; want nothing due", p.Point, n, err)
		}
		restart := p.Due + limits.Runner
		r.clock.Set(wall(restart))
		runner = r.started(f)
		n, err := r.boot(runner, i+1)
		if err != nil {
			return fmt.Errorf("the boot r after the %s point: %w", p.Point, err)
		}
		if n != 1 {
			return fmt.Errorf("%w: the boot r after the %s point delivered %d events; want that point's", errPointMissed, p.Point, n)
		}
		act := map[string]composed.TableEffectKind{
			string(composed.PointWork): composed.OwnerNotice, string(composed.PointController): composed.ControllerNotice,
			string(composed.PointOutage): composed.OutageJoin,
		}[p.Point]
		if err := r.pointApplied(p, restart, act); err != nil {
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
		case composed.PointController:
			want.controller++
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

// opened applies the planner's report at the rig clock's now and answers the obligation it opens,
// the implementer's owed task, whose episode is its owe effect's id, and the runner time of the
// apply.
func opened(r *rig, report workflow.Report) (composed.ID, core.Time) {
	r.t.Helper()
	result := r.apply(report.Key, workflow.NewReport(0, report))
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
// (rig.adapter) and a new runner of them, owning the rig project's issues. f, if set, is a runner
// that loses at its restart what the real one keeps.
func (r *rig) started(f *runnerFault) *workflowRunner {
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
	return owning(workflowcore.Runner(r.pool, r.adapter()).WithClock(clock), project)
}

// boot is the boot of a daemon started again: the core's restart applied to each subject the runner
// holds, under the boot's key (internal/daemon/workflow.go, restartCore and bootFact), then the
// boot's sweep (corerun/doc.go, guarantee 3). It answers how many events the sweep delivered.
func (r *rig) boot(runner *workflowRunner, n int) (int, error) {
	subjects, err := runner.Subjects(r.t.Context())
	if err != nil {
		return 0, err
	}
	if !slices.Contains(subjects, issueKey) {
		return 0, fmt.Errorf("%w: it holds the subjects %v, not %s", errNotOwned, subjects, issueKey)
	}
	key := fmt.Sprintf("boot:LEGION:%d", n)
	for _, subject := range subjects {
		if _, err := runner.Apply(r.t.Context(), subject, key, workflowcore.Event(subject, workflow.NewRestart(0))); err != nil {
			return 0, fmt.Errorf("apply the restart to %s: %w", subject, err)
		}
	}
	return runner.Sweep(r.t.Context())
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

// refuseCommits has the store refuse at COMMIT each transaction that spends a key: a deferred
// constraint trigger on core_events, whose insert is an apply's last write, so the whole apply runs
// and the server then answers its commit with an error. accept drops the trigger.
func (r *rig) refuseCommits() (accept func()) {
	r.t.Helper()
	exec := func(statement string) {
		r.t.Helper()
		if _, err := r.pool.Exec(r.t.Context(), statement); err != nil {
			r.t.Fatalf("%s: %v", statement, err)
		}
	}
	exec(`create function refuse_commit() returns trigger language plpgsql as $$
		begin raise exception 'the store refuses this commit'; end $$`)
	exec(`create constraint trigger refuse_commit after insert on core_events
		deferrable initially deferred for each row execute function refuse_commit()`)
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
	var effects []composed.WorkflowDeliveryEffect
	if err := json.Unmarshal(applied[0].Effects, &effects); err != nil {
		r.t.Fatal(err)
	}
	if len(effects) != 1 || effects[0].Part != composed.PartTable || effects[0].Workflow.Table.Kind != act {
		return fmt.Errorf("the %s point's apply emitted %+v; want its %s alone", p.Point, effects, act)
	}
	return nil
}

// acts counts the table's acts on one obligation the outbox holds: owner notices, controller
// notices and outage joins naming it.
type acts struct{ owner, controller, outage int }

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
		if n.Kind == record.CoreObligationControllerNotice && names(n.Obligation) {
			a.controller++
		}
	}
	for _, o := range payloads[record.CoreOutage](r, record.OutboxKindCoreOutage) {
		if o.Action == "join" && names(o.Obligation) {
			a.outage++
		}
	}
	return a
}

type obligationPoint struct {
	ID    core.EffectID
	Due   core.Time
	Point string
}

// key is the key the runner's sweep applies p's event under (corerun's deliverPoint).
func (p obligationPoint) key() string { return fmt.Sprintf("point:LEGION:%d", p.ID) }

type liveObligation struct {
	Issue      string
	Generation int64
}

type keptEffect struct {
	ID     core.EffectID
	Kind   string
	Due    core.Time
	Effect string
}

type queuedStart struct {
	ID      int64
	Payload string
}

// holding is what the store holds of one obligation: its table entry, its points and live row, and
// beside them the issue's kept effects and queued starts.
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
		points: collect[obligationPoint](r, `select id, due, point from core_obligation_points
			where core = $1 and project = 'LEGION' and kind = $2 and subject = $3 and episode = $4 order by due, id`,
			workflowcore.Name, id.Kind, id.Subject, id.Episode),
		live: collect[liveObligation](r, `select issue, generation from core_live_obligations
			where core = $1 and project = 'LEGION' and kind = $2 and subject = $3 and episode = $4`,
			workflowcore.Name, id.Kind, id.Subject, id.Episode),
		kept: collect[keptEffect](r, `select id, kind, due, effect::text from core_effects where core = $1 and subject = $2 order by id`,
			workflowcore.Name, issueKey),
		starts: collect[queuedStart](r, `select id, payload::text from outbox
			where issue = $1 and kind = 'supervise' and payload->>'op' = 'start' order by id`, issueKey),
	}
	for _, entry := range r.projectState().Workflow.Table.Entries {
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

// acted answers an error unless h is was after p's act alone: p's row gone and its act marked on the
// entry, whose identity, owner, creation, points and deadline stay, and all else unchanged.
func (h holding) acted(was holding, p composed.Point) error {
	want := was
	want.points = slices.DeleteFunc(slices.Clone(was.points), func(q obligationPoint) bool { return q.Point == string(p) })
	switch p {
	case composed.PointWork:
		want.entry.WorkDue, want.entry.OwnerTold = true, true
	case composed.PointController:
		want.entry.ControllerTold = true
	case composed.PointOutage:
		want.entry.Outage = 1
	}
	return h.same(want)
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
// reads the runner time of the project's last apply as now.
func resumeAtLastApply(r *rig) corerun.Clock {
	r.t.Helper()
	var last core.Time
	if err := r.pool.QueryRow(r.t.Context(), `select now from core_obligation_tables where core = $1 and project = 'LEGION'`,
		workflowcore.Name).Scan(&last); err != nil {
		r.t.Fatal(err)
	}
	return stoppedClock(wall(last))
}

type stoppedClock time.Time

func (c stoppedClock) Now() time.Time { return time.Time(c) }

// wall is runner time t on the clock.
func wall(t core.Time) time.Time { return time.UnixMilli(int64(t)).UTC() }
