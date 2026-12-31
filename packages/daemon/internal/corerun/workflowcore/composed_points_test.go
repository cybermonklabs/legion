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

	"github.com/cybermonklabs/legion/packages/daemon/internal/core"
	composed "github.com/cybermonklabs/legion/packages/daemon/internal/core/daemon"
	"github.com/cybermonklabs/legion/packages/daemon/internal/core/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/corerun"
	"github.com/cybermonklabs/legion/packages/daemon/internal/corerun/workflowcore"
	"github.com/cybermonklabs/legion/packages/daemon/internal/fault"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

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

const (
	runnerStep core.Time = 10_000
	turnSpan   core.Time = 60_000
	startStage core.Time = 1_800_000
)

const outboxLease = 30 * time.Second

var (
	errObligationMoved = errors.New("the obligation's entry or live rows changed")
	errEffectDropped   = errors.New("the kept effect of the owed task is gone or changed")
	errStartDropped    = errors.New("the queued start that carries the owed task is gone or changed")
	errNotOnce         = errors.New("the event did not apply exactly once")
	errResultLate      = errors.New("the result applied at another runner time than the end of its stage")
	errRepeatActed     = errors.New("the receiver acted on a repeated effect")
)

const rigProject = "LEGION"

type workflowRunner = corerun.Runner[composed.WorkflowState, composed.WorkflowEvent, composed.WorkflowEffect]

type runnerFault struct {
	lose       func(*rig)
	change     func(*rig, *changedCore)
	resultLate bool
}

type rigDaemon struct {
	*workflowRunner
	r       *rig
	project string
	clock   corerun.Clock
}

func (d *rigDaemon) Sweep(context.Context) (int, error) {
	return d.r.outboxPoints(d.workflowRunner, d.project, d.clock.Now())
}

func (r *rig) daemonOf(runner *workflowRunner, project string, clock corerun.Clock) *rigDaemon {
	return &rigDaemon{workflowRunner: runner.WithClock(clock), r: r, project: project, clock: clock}
}

func (r *rig) daemon() *rigDaemon {
	return r.daemonOf(r.runner(), rigProject, r.clock)
}

type runnerControl struct {
	name   string
	fault  runnerFault
	caught error
}

func TestRunnerKeepsObligations(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name     string
		check    func(*rig, workflow.Report, *runnerFault) error
		controls []runnerControl
	}{
		{"a restart between an effect and its result keeps the obligation", restartKeepsUnknownEffect, []runnerControl{
			{"the restart drops the kept effect whose result is unknown",
				runnerFault{lose: losing(`delete from core_effects where core = 'workflow'`)}, errEffectDropped},
			{"the restart drops the queued start whose result is unknown",
				runnerFault{lose: losing(`delete from outbox where kind = 'supervise' and payload->>'owedEffect' is not null`)}, errStartDropped},
		}},
		{"a start at the end of its stage keeps the obligation", startAtTheEndOfItsStage, []runnerControl{
			{"the runner drops the start's result", runnerFault{change: dropsResults}, errNotOnce},
			{"the runner applies the start's result after the end of its stage", runnerFault{resultLate: true}, errResultLate},
		}},
		{"a receiver ignores a repeated effect", repeatIgnoredByItsReceiver, []runnerControl{
			{"the receiver acts on the repeat", runnerFault{change: actsOnRepeats}, errRepeatActed},
		}},
		{"a refused commit of a report keeps the obligation", refusedReport, []runnerControl{
			{"the report's settle of the owed task is taken outside the refused commit", runnerFault{change: settlesReportsOutside}, errEffectDropped},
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

	r.clock.Set(wall(at + runnerStep))
	runner := r.started(f)
	if err := r.holding(id).same(before); err != nil {
		return fmt.Errorf("across the restart: %w", err)
	}
	if n, err := r.boot(runner); n != 0 || err != nil {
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

	r.clock.Set(wall(repeat + turnSpan))
	result, err := runner.Apply(r.t.Context(), issueKey, workflowcore.DeliveredKey(owed), workflowcore.Event(issueKey, workflow.NewDelivered(0, owed)))
	if err != nil || result.Repeat || !result.Spent {
		return fmt.Errorf("%w: the result applied %+v, %v; want a first apply that spends its key", errNotOnce, result, err)
	}
	ended := r.holding(id)
	if ended.open || len(ended.live) != 0 || slices.ContainsFunc(ended.kept, func(k keptEffect) bool { return k.ID == owed }) {
		return fmt.Errorf("%w: after its result the store holds entry %+v (open %t), live rows %+v and kept %+v; want the obligation ended",
			errNotOnce, ended.entry, ended.open, ended.live, ended.kept)
	}
	state := r.projectState()

	r.clock.Set(wall(repeat + turnSpan + runnerStep))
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

func opened(r *rig, report workflow.Report) (composed.ID, core.Time) {
	r.t.Helper()
	return openedBy(r, r.daemon(), report)
}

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

func (r *rig) started(f *runnerFault) *rigDaemon {
	r.t.Helper()
	if f != nil && f.lose != nil {
		f.lose(r)
	}
	return r.built(f, r.clock, rigProject)
}

func (r *rig) boot(d *rigDaemon) (int, error) {
	return d.Sweep(r.t.Context())
}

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
			if err := r.finish(row); err != nil && !errors.Is(err, record.ErrOutboxLeaseLost) {
				r.t.Fatalf("finish the core_point row %d: %v", row.ID, err)
			}
		}
		if !ran {
			return applied, first
		}
	}
}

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

type holding struct {
	entry  composed.Entry
	open   bool
	live   []liveObligation
	kept   []keptEffect
	starts []queuedStart
}

func (r *rig) holding(id composed.ID) holding {
	r.t.Helper()
	h := holding{
		live: collect[liveObligation](r, `select issue, generation from core_live_obligations
			where core = $1 and project = 'LEGION' and kind = $2 and subject = $3 and episode = $4`,
			workflowcore.Name, id.Kind, id.Subject, id.Episode),
		kept: collect[keptEffect](r, `select id, kind, effect::text from core_effects where core = $1 and subject = $2 order by id`,
			workflowcore.Name, issueKey),
		starts: collect[queuedStart](r, `select id, payload::text from outbox
			where issue = $1 and kind = 'supervise' and payload->>'op' = 'start' order by id`, issueKey),
	}
	for _, entry := range r.projectState().Table.Entries {
		if entry.ID == id {
			h.entry, h.open = entry, true
		}
	}
	return h
}

func (h holding) same(was holding) error {
	if h.open != was.open || h.entry != was.entry || !slices.Equal(h.live, was.live) {
		return fmt.Errorf("%w: the store holds entry %+v (open %t) and live rows %+v; it held %+v (open %t) and %+v",
			errObligationMoved, h.entry, h.open, h.live, was.entry, was.open, was.live)
	}
	if !slices.Equal(h.kept, was.kept) {
		return fmt.Errorf("%w: the store keeps %+v; it kept %+v", errEffectDropped, h.kept, was.kept)
	}
	if !slices.Equal(h.starts, was.starts) {
		return fmt.Errorf("%w: the outbox queues %+v; it queued %+v", errStartDropped, h.starts, was.starts)
	}
	return nil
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

func losing(statement string) func(*rig) {
	return func(r *rig) {
		r.t.Helper()
		if _, err := r.pool.Exec(r.t.Context(), statement); err != nil {
			r.t.Fatalf("%s: %v", statement, err)
		}
	}
}

func wall(t core.Time) time.Time { return time.UnixMilli(int64(t)).UTC() }
