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

	"github.com/sjawhar/legion/daemon/internal/core"
	composed "github.com/sjawhar/legion/daemon/internal/core/daemon"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const refusedTries = 3

func startAtTheEndOfItsStage(r *rig, report workflow.Report, f *runnerFault) error {
	id, at := opened(r, report)
	owed := core.EffectID(id.Episode)
	runner := r.built(f, r.clock, rigProject)
	was := r.holding(id)
	send := r.sent(was.onlyStart(r.t), wall(at))
	work := was.point(r.t, composed.PointWork)
	r.clock.Set(wall(work.Due + limits.Runner))
	if n, err := runner.Sweep(r.t.Context()); n != 1 || err != nil {
		return fmt.Errorf("%w: the sweep r after the work point delivered %d, %v; want the work point", errNotOnce, n, err)
	}
	if err := r.holding(id).acted(was, composed.PointWork); err != nil {
		return fmt.Errorf("after the work point: %w", err)
	}
	kept := r.holding(id)
	end := at + limits.Start/2
	r.clock.Set(wall(end))
	if n, err := runner.Sweep(r.t.Context()); n != 0 || err != nil {
		return fmt.Errorf("%w: at the end of the start's stage the sweep delivered %d, %v; want nothing due", errObligationMoved, n, err)
	}
	if err := r.holding(id).same(kept); err != nil {
		return fmt.Errorf("at the end of the start's stage: %w", err)
	}
	if f != nil && f.resultLate {
		r.clock.Set(wall(kept.point(r.t, composed.PointAlert).Due + limits.Runner))
		if _, err := runner.Sweep(r.t.Context()); err != nil {
			return err
		}
	}
	result, err := runner.Apply(r.t.Context(), issueKey, workflowcore.DeliveredKey(owed), workflowcore.Event(issueKey, workflow.NewDelivered(0, owed)))
	if err != nil || result.Repeat {
		return fmt.Errorf("%w: the result applied %+v, %v; want a first apply", errNotOnce, result, err)
	}
	if result.At != end {
		return fmt.Errorf("%w: the start's result came back at %d, the end of its stage, and applied at %d", errResultLate, end, result.At)
	}
	if ended := r.holding(id); ended.open || len(ended.points) != 0 || len(ended.live) != 0 ||
		slices.ContainsFunc(ended.kept, func(k keptEffect) bool { return k.ID == owed }) {
		return fmt.Errorf("%w: after its result the store holds entry %+v (open %t), points %+v, live rows %+v and kept %+v; want the obligation ended",
			errNotOnce, ended.entry, ended.open, ended.points, ended.live, ended.kept)
	}
	if queued := r.acts(id); queued != (acts{owner: 1}) {
		return fmt.Errorf("%w: when the start's result applied the acts queued are %+v; want the owner told once and no other act", errResultLate, queued)
	}
	if err := r.finish(send); err != nil {
		return fmt.Errorf("%w: the lane's finish of the start: %w", errStartDropped, err)
	}
	for _, p := range kept.points {
		r.clock.Set(wall(p.Due + limits.Runner))
		if n, err := runner.Sweep(r.t.Context()); n != 0 || err != nil {
			return fmt.Errorf("%w: r after the ended obligation's %s point the sweep delivered %d, %v; want nothing", errNotOnce, p.Point, n, err)
		}
	}
	if queued := r.acts(id); queued != (acts{owner: 1}) {
		return fmt.Errorf("%w: after the obligation ended the acts queued are %+v; want the owner told once", errNotOnce, queued)
	}
	return nil
}

func repeatIgnoredByItsReceiver(r *rig, report workflow.Report, f *runnerFault) error {
	id, at := opened(r, report)
	owed := core.EffectID(id.Episode)
	runner := r.built(f, r.clock, rigProject)
	start := r.holding(id).onlyStart(r.t)
	first := r.sent(start, wall(at))
	answered := at + limits.Turn
	r.clock.Set(wall(answered))
	deliver := func() (corerun.Result[composed.WorkflowEffect], error) {
		return runner.Apply(r.t.Context(), issueKey, workflowcore.DeliveredKey(owed), workflowcore.Event(issueKey, workflow.NewDelivered(0, owed)))
	}
	result, err := deliver()
	if err != nil || result.Repeat {
		return fmt.Errorf("%w: the result applied %+v, %v; want a first apply", errNotOnce, result, err)
	}
	ended := r.holding(id)
	if ended.open || len(ended.points) != 0 || len(ended.live) != 0 {
		return fmt.Errorf("%w: after its result the store holds entry %+v (open %t), points %+v and live rows %+v; want the obligation ended",
			errNotOnce, ended.entry, ended.open, ended.points, ended.live)
	}

	restart := answered + limits.Runner
	r.clock.Set(wall(restart))
	runner = r.started(f)
	if n, err := r.boot(runner); n != 0 || err != nil {
		return fmt.Errorf("the boot delivered %d, %v; want nothing due", n, err)
	}
	again, claimed := r.claim(start.ID, wall(restart))
	if !claimed {
		return fmt.Errorf("%w: the lane could not claim start %d again once the stopped daemon's lease lapsed", errStartDropped, start.ID)
	}
	if resent, sent := decodeStart(r.t, again.Payload), decodeStart(r.t, first.Payload); !reflect.DeepEqual(resent, sent) {
		return fmt.Errorf("%w: the repeat sends %+v; the first send was %+v", errStartDropped, resent, sent)
	}
	was := r.stored()
	r.clock.Set(wall(restart + limits.Turn))
	repeated, err := deliver()
	if err != nil || !repeated.Repeat || repeated.At != result.At || !reflect.DeepEqual(repeated.Effects, result.Effects) {
		return fmt.Errorf("%w: the repeated result applied %+v, %v; want the first apply's answer %+v, a repeat", errRepeatActed, repeated, err, result)
	}
	if now := r.stored(); now != was {
		return fmt.Errorf("%w: the repeated result changed the store from %+v to %+v", errRepeatActed, was, now)
	}
	if err := r.holding(id).same(ended); err != nil {
		return fmt.Errorf("%w: %w", errRepeatActed, err)
	}
	if err := r.finish(first); !errors.Is(err, record.ErrOutboxLeaseLost) {
		return fmt.Errorf("%w: the first send's finish, late, answered %v; want its lease lost", errRepeatActed, err)
	}
	if err := r.finish(again); err != nil {
		return fmt.Errorf("%w: the lane's finish of the repeat: %w", errStartDropped, err)
	}
	return nil
}

func sourceTimeKept(r *rig, report workflow.Report, f *runnerFault) error {
	runner := r.built(f, r.clock, rigProject)
	id, _ := openedBy(r, runner, report)
	was := r.holding(id)
	work := was.point(r.t, composed.PointWork)
	if source, asked := r.asked(report.Key, work.ID); !asked || source != was.entry.WorkPoint {
		return fmt.Errorf("%w: the open stored the source time %d (asked %t) of the work point's event %d; its point is %d",
			errSourceTime, source, asked, work.ID, was.entry.WorkPoint)
	}
	at := work.Due + limits.Runner
	r.clock.Set(wall(at))
	if n, err := runner.Sweep(r.t.Context()); n != 1 || err != nil {
		return fmt.Errorf("%w: the sweep r after the work point delivered %d, %v; want the work point", errNotOnce, n, err)
	}
	if err := r.pointApplied(work, at, composed.OwnerNotice); err != nil {
		return fmt.Errorf("%w: %w", errNotOnce, err)
	}
	if source, asked := r.asked(report.Key, work.ID); !asked || source != was.entry.WorkPoint {
		return fmt.Errorf("%w: once the work point's event applied at runner time %d the store holds its source time %d (asked %t); want its point %d",
			errSourceTime, at, source, asked, was.entry.WorkPoint)
	}
	return nil
}

func refusedForATime(r *rig, report workflow.Report, f *runnerFault) error {
	id, _ := opened(r, report)
	runner := r.built(f, r.clock, rigProject)
	was := r.holding(id)
	work := was.point(r.t, composed.PointWork)
	at, err := r.refused(refusedTries, work.Due, id, work.key(), swept(r, runner))
	if err != nil {
		return err
	}
	r.clock.Set(wall(at))
	if n, err := runner.Sweep(r.t.Context()); n != 1 || err != nil {
		return fmt.Errorf("%w: the try once the store accepts delivered %d, %v; want the work point", errNotOnce, n, err)
	}
	if err := r.holding(id).acted(was, composed.PointWork); err != nil {
		return fmt.Errorf("once the store accepts: %w", err)
	}
	if err := r.pointApplied(work, at, composed.OwnerNotice); err != nil {
		return fmt.Errorf("%w: %w", errNotOnce, err)
	}
	if n, err := runner.Sweep(r.t.Context()); n != 0 || err != nil {
		return fmt.Errorf("%w: a sweep after the accepted try delivered %d, %v; want none", errNotOnce, n, err)
	}
	if queued := r.acts(id); queued != (acts{owner: 1}) {
		return fmt.Errorf("%w: the acts queued are %+v; want the owner told once", errNotOnce, queued)
	}
	return nil
}

func refusedReport(r *rig, report workflow.Report, f *runnerFault) error {
	id, at := opened(r, report)
	r.seedPullRequest(record.PullRequest{State: record.PullRequestOpen, HeadSHA: "c2"})
	runner := r.built(f, r.clock, rigProject)
	implemented := workflow.Report{Key: "handoff:LEGION-208:7:7:7:implementer:implementing:default:0:1:c2:", Claim: r.owedClaim(core.EffectID(id.Episode)),
		Role: "implementer", Task: "default", Generation: 7, Serving: 7, Entry: 1, Commit: "c2",
		Body: `{"head":"c2"}`, Record: "rec-implement", Version: 1, Session: "ses-implementer"}
	apply := func() (corerun.Result[composed.WorkflowEffect], error) {
		return runner.Apply(r.t.Context(), issueKey, implemented.Key, workflowcore.Event(issueKey, workflow.NewReport(0, implemented)))
	}
	retry, err := r.refused(1, at+limits.Turn, id, implemented.Key, func() error {
		_, err := apply()
		return err
	})
	if err != nil {
		return err
	}
	r.clock.Set(wall(retry))
	result, err := apply()
	if err != nil || result.Repeat || !result.Spent || result.At != retry {
		return fmt.Errorf("%w: the retry applied %+v, %v; want a first apply at %d that spends its key", errNotOnce, result, err, retry)
	}
	if ended := r.holding(id); ended.open || len(ended.points) != 0 || len(ended.live) != 0 ||
		slices.ContainsFunc(ended.kept, func(k keptEffect) bool { return k.ID == core.EffectID(id.Episode) }) {
		return fmt.Errorf("%w: after the retry the store holds entry %+v (open %t), points %+v, live rows %+v and kept %+v; want the obligation ended",
			errNotOnce, ended.entry, ended.open, ended.points, ended.live, ended.kept)
	}
	again, err := apply()
	if err != nil || !again.Repeat || again.At != result.At {
		return fmt.Errorf("%w: the report again applied %+v, %v; want the retry's answer, a repeat", errNotOnce, again, err)
	}
	return nil
}

func refusedPoint(p composed.Point) func(*rig, workflow.Report, *runnerFault) error {
	return func(r *rig, report workflow.Report, f *runnerFault) error {
		id, _ := opened(r, report)
		runner := r.built(f, r.clock, rigProject)
		was := r.holding(id)
		for i, q := range was.points {
			if q.Point == string(p) {
				break
			}
			r.clock.Set(wall(soleSweep(was.points, i)))
			if n, err := runner.Sweep(r.t.Context()); n != 1 || err != nil {
				return fmt.Errorf("%w: the sweep r after the %s point delivered %d, %v; want that point", errNotOnce, q.Point, n, err)
			}
		}
		before := r.holding(id)
		target := before.point(r.t, p)
		queued := r.acts(id)
		retry, err := r.refused(1, target.Due, id, target.key(), swept(r, runner))
		if err != nil {
			return err
		}
		if rest := before.points; len(rest) > 1 && rest[1].Due <= retry {
			retry = rest[1].Due - 1
		}
		r.clock.Set(wall(retry))
		if n, err := runner.Sweep(r.t.Context()); n != 1 || err != nil {
			return fmt.Errorf("%w: the retry delivered %d, %v; want the %s point", errNotOnce, n, err, p)
		}
		if err := r.holding(id).acted(before, p); err != nil {
			return fmt.Errorf("after the retry: %w", err)
		}
		if err := r.pointApplied(target, retry, pointActs[string(p)]); err != nil {
			return fmt.Errorf("%w: %w", errNotOnce, err)
		}
		switch p {
		case composed.PointAlert:
			queued.issue++
		case composed.PointOutage:
			queued.outage++
		}
		if now := r.acts(id); now != queued {
			return fmt.Errorf("%w: after the retry the acts queued are %+v; want %+v", errNotOnce, now, queued)
		}
		if n, err := runner.Sweep(r.t.Context()); n != 0 || err != nil {
			return fmt.Errorf("%w: a sweep after the retry delivered %d, %v; want none", errNotOnce, n, err)
		}
		return nil
	}
}

func restartBetweenActAndResult(r *rig, report workflow.Report, f *runnerFault) error {
	id, _ := opened(r, report)
	was := r.holding(id)
	runner := r.built(f, r.clock, rigProject)
	for _, group := range pointGroups(was.points) {
		names := make([]string, len(group))
		want := was
		for j, p := range group {
			names[j] = p.Point
			want = want.after(composed.Point(p.Point))
		}
		sent := group[0].Due + limits.Runner
		r.clock.Set(wall(sent))
		if n, err := runner.Sweep(r.t.Context()); n != len(group) || err != nil {
			return fmt.Errorf("%w: the sweep r after the %s point delivered %d, %v; want the points %v", errNotOnce, group[0].Point, n, err, names)
		}
		if copies := r.actRows(id, record.OutboxKindControllerNotice); len(copies) != 0 {
			return fmt.Errorf("%w: the sweep queued controller or alert rows %+v; want none for this obligation", errNotOnce, copies)
		}
		now := r.holding(id)
		if err := now.same(want); err != nil {
			return fmt.Errorf("after the points %v: %w", names, err)
		}
		kinds := make([]record.OutboxKind, len(group))
		rows := make([]queuedAct, len(group))
		firsts := make([]record.OutboxRow, len(group))
		for j, p := range group {
			kinds[j] = actKinds[p.Point]
			queued := r.actRows(id, kinds[j])
			if len(queued) != 1 {
				return fmt.Errorf("%w: the sweep r after the %s point queued the %s rows %+v; want one", errNotOnce, p.Point, kinds[j], queued)
			}
			rows[j] = queued[0]
			first, claimed := r.claim(rows[j].ID, wall(sent))
			if !claimed {
				r.t.Fatalf("the outbox's lane could not claim the %s row %d as it was queued", kinds[j], rows[j].ID)
			}
			firsts[j] = first
		}

		r.clock.Set(wall(sent + limits.Runner))
		runner = r.started(f)
		if n, err := r.boot(runner); n != 0 || err != nil {
			return fmt.Errorf("the boot r after the %v's send delivered %d, %v; want nothing due", kinds, n, err)
		}
		if err := r.holding(id).same(now); err != nil {
			return fmt.Errorf("across the restart after the %v's send: %w", kinds, err)
		}
		for j, row := range rows {
			if queued := r.actRows(id, kinds[j]); len(queued) != 1 || queued[0].ID != row.ID || !sameJSON(r, queued[0].Payload, row.Payload) {
				return fmt.Errorf("%w: after the restart the outbox holds the %s rows %+v; it held %+v", errActDropped, kinds[j], queued, row)
			}
		}
		repeat := sent + core.Time(outboxLease.Milliseconds())
		r.clock.Set(wall(repeat))
		for j, row := range rows {
			kind := kinds[j]
			again, claimed := r.claim(row.ID, wall(repeat))
			if !claimed || !sameJSON(r, again.Payload, row.Payload) {
				return fmt.Errorf("%w: once the stopped daemon's lease lapsed the lane claimed the %s row %d again %t, holding %s; it held %s",
					errActDropped, kind, row.ID, claimed, again.Payload, row.Payload)
			}
			if err := r.finish(firsts[j]); !errors.Is(err, record.ErrOutboxLeaseLost) {
				return fmt.Errorf("%w: the first send's finish of the %s, late, answered %v; want its lease lost", errNotOnce, kind, err)
			}
			if err := r.finish(again); err != nil {
				return fmt.Errorf("%w: the lane's finish of the repeated %s: %w", errNotOnce, kind, err)
			}
			if queued := r.actRows(id, kind); len(queued) != 0 {
				return fmt.Errorf("%w: after its result the outbox holds the %s rows %+v; want none", errNotOnce, kind, queued)
			}
		}
		if n, err := runner.Sweep(r.t.Context()); n != 0 || err != nil {
			return fmt.Errorf("%w: a sweep after the %v's result delivered %d, %v; want none", errNotOnce, kinds, n, err)
		}
		if err := r.holding(id).same(now); err != nil {
			return fmt.Errorf("after the %v's result: %w", kinds, err)
		}
		was = now
	}
	return nil
}

func downtimeAcrossEveryPoint(r *rig, report workflow.Report, f *runnerFault) error {
	id, _ := opened(r, report)
	was := r.holding(id)
	points := was.points
	if len(points) != 3 || points[0].Point != string(composed.PointWork) || points[2].Point != string(composed.PointOutage) {
		r.t.Fatalf("the obligation %+v has the points %+v; want its work, alert and outage points in order", was.entry, points)
	}
	runner := r.built(f, r.clock, rigProject)
	r.clock.Set(wall(points[0].Due - limits.Runner))
	if n, err := runner.Sweep(r.t.Context()); n != 0 || err != nil {
		return fmt.Errorf("r before the work point the sweep delivered %d, %v; want nothing due", n, err)
	}
	restart := points[2].Due + limits.Runner
	r.clock.Set(wall(restart))
	runner = r.started(f)
	n, err := r.boot(runner)
	if err != nil {
		return fmt.Errorf("the boot after the three points: %w", err)
	}
	if n != len(points) {
		return fmt.Errorf("%w: the one boot after the %d points delivered %d events; want each point's", errPointMissed, len(points), n)
	}
	if copies := r.actRows(id, record.OutboxKindControllerNotice); len(copies) != 0 {
		return fmt.Errorf("%w: the boot queued controller or alert rows %+v; want none for this obligation", errNotOnce, copies)
	}
	want := was
	var order []int64
	for _, p := range points {
		if err := r.pointApplied(p, restart, pointActs[p.Point]); err != nil {
			return fmt.Errorf("%w: %w", errPointMissed, err)
		}
		rows := r.actRows(id, actKinds[p.Point])
		if len(rows) != 1 {
			return fmt.Errorf("%w: after the boot the outbox holds the %s rows %+v; want the %s point's one", errNotOnce, actKinds[p.Point], rows, p.Point)
		}
		order = append(order, rows[0].ID)
		want = want.after(composed.Point(p.Point))
	}
	if !slices.IsSorted(order) {
		return fmt.Errorf("%w: the boot queued the acts of the work, alert and outage points as the outbox rows %v; want them in the points' order",
			errPointMissed, order)
	}
	now := r.holding(id)
	if err := now.same(want); err != nil {
		return fmt.Errorf("after the boot: %w", err)
	}
	if restart > now.entry.Deadline {
		return fmt.Errorf("the points' events applied at %d, after the deadline %d", restart, now.entry.Deadline)
	}
	if n, err := runner.Sweep(r.t.Context()); n != 0 || err != nil {
		return fmt.Errorf("%w: a second sweep after the boot delivered %d, %v; want none", errNotOnce, n, err)
	}
	if queued := r.acts(id); queued != (acts{owner: 1, issue: 1, outage: 1}) {
		return fmt.Errorf("%w: after the boot the acts queued are %+v; want each once", errNotOnce, queued)
	}
	return nil
}

func (r *rig) built(f *runnerFault, clock corerun.Clock, project string) *rigDaemon {
	if f == nil || f.change == nil {
		return r.daemonOf(workflowcore.Runner(r.facts, r.adapter()), project, clock)
	}
	c := &changedCore{ComposedCore: workflowcore.Composed(r.adapter())}
	f.change(r, c)
	return r.daemonOf(corerun.NewComposed[composed.WorkflowState, composed.WorkflowEvent, composed.WorkflowEffect](r.facts, c), project, clock)
}

type changedCore struct {
	workflowcore.ComposedCore
	step func(ctx context.Context, tx pgx.Tx, subject string, s composed.WorkflowState, e composed.WorkflowEvent) (
		composed.WorkflowState, []composed.WorkflowEffect, error)
	unspent    func(composed.WorkflowEvent) bool
	pointEvent func(ctx context.Context, tx pgx.Tx, p corerun.Point) (composed.WorkflowEvent, bool, error)
	settle     func(ctx context.Context, tx pgx.Tx) error
}

func (c *changedCore) ComposedStep(ctx context.Context, tx pgx.Tx, subject string, s composed.WorkflowState, e composed.WorkflowEvent) (
	composed.WorkflowState, []composed.WorkflowEffect, error,
) {
	if c.step != nil {
		return c.step(ctx, tx, subject, s, e)
	}
	return c.ComposedCore.ComposedStep(ctx, tx, subject, s, e)
}

func (c *changedCore) Spent(e composed.WorkflowEvent, was, next composed.WorkflowState) bool {
	return (c.unspent == nil || !c.unspent(e)) && c.ComposedCore.Spent(e, was, next)
}

func (c *changedCore) PointEvent(ctx context.Context, tx pgx.Tx, p corerun.Point) (composed.WorkflowEvent, bool, error) {
	if c.pointEvent != nil {
		return c.pointEvent(ctx, tx, p)
	}
	return c.ComposedCore.PointEvent(ctx, tx, p)
}

func (c *changedCore) SettleFact(ctx context.Context, tx pgx.Tx) error {
	if c.settle != nil {
		return c.settle(ctx, tx)
	}
	return c.ComposedCore.SettleFact(ctx, tx)
}

func delivered(e composed.WorkflowEvent) bool {
	return e.Part == composed.PartWorkflow && e.Workflow.Kind == workflow.EventDelivered
}

func dropsResults(_ *rig, c *changedCore) {
	c.step = func(ctx context.Context, tx pgx.Tx, subject string, s composed.WorkflowState, e composed.WorkflowEvent) (
		composed.WorkflowState, []composed.WorkflowEffect, error,
	) {
		if delivered(e) {
			return s, nil, nil
		}
		return c.ComposedCore.ComposedStep(ctx, tx, subject, s, e)
	}
}

func actsOnRepeats(_ *rig, c *changedCore) { c.unspent = delivered }

func asksPointsAtRunnerTime(_ *rig, c *changedCore) {
	c.step = func(ctx context.Context, tx pgx.Tx, subject string, s composed.WorkflowState, e composed.WorkflowEvent) (
		composed.WorkflowState, []composed.WorkflowEffect, error,
	) {
		next, effects, err := c.ComposedCore.ComposedStep(ctx, tx, subject, s, e)
		at := e.Workflow.At
		if e.Part == composed.PartTable {
			at = e.Table.At
		}
		for i, f := range effects {
			if f.Part == composed.PartTable && f.Table.Kind == composed.AskPoint {
				effects[i].Table.At = at
			}
		}
		return next, effects, err
	}
}

func takesPointsOutside(kept int) func(*rig, *changedCore) {
	return func(r *rig, c *changedCore) {
		tries := 0
		var take func() error
		c.pointEvent = func(ctx context.Context, tx pgx.Tx, p corerun.Point) (composed.WorkflowEvent, bool, error) {
			event, due, err := c.ComposedCore.PointEvent(ctx, tx, p)
			if err == nil && due {
				if tries++; tries > kept {
					take = func() error {
						_, err := r.pool.Exec(r.t.Context(), `delete from outbox where kind = 'core_point' and project = $1 and (payload->>'id')::bigint = $2`,
							p.Project, p.ID)
						return err
					}
				}
			}
			return event, due, err
		}
		c.settle = func(ctx context.Context, tx pgx.Tx) error {
			if err := c.ComposedCore.SettleFact(ctx, tx); err != nil || take == nil {
				return err
			}
			defer func() { take = nil }()
			return take()
		}
	}
}

func settlesReportsOutside(r *rig, c *changedCore) {
	c.step = func(ctx context.Context, tx pgx.Tx, subject string, s composed.WorkflowState, e composed.WorkflowEvent) (
		composed.WorkflowState, []composed.WorkflowEffect, error,
	) {
		next, effects, err := c.ComposedCore.ComposedStep(ctx, tx, subject, s, e)
		if err != nil || e.Part != composed.PartWorkflow || e.Workflow.Kind != workflow.EventReport || len(s.Issues) != 1 || len(next.Issues) != 1 {
			return next, effects, err
		}
		for _, owed := range s.Issues[0].Owed {
			if slices.ContainsFunc(next.Issues[0].Owed, func(left workflow.Owed) bool { return left.Effect == owed.Effect }) {
				continue
			}
			if _, err := r.pool.Exec(r.t.Context(), `delete from core_effects where core = $1 and subject = $2 and id = $3`,
				workflowcore.Name, subject, owed.Effect); err != nil {
				return next, effects, err
			}
		}
		return next, effects, nil
	}
}

func deliversOnlyTheFirstPoint(_ *rig, c *changedCore) {
	delivered := false
	c.pointEvent = func(ctx context.Context, tx pgx.Tx, p corerun.Point) (composed.WorkflowEvent, bool, error) {
		if delivered {
			return composed.WorkflowEvent{}, false, nil
		}
		event, due, err := c.ComposedCore.PointEvent(ctx, tx, p)
		delivered = due && err == nil
		return event, due, err
	}
}

func swept(r *rig, runner *rigDaemon) func() error {
	return func() error {
		_, err := runner.Sweep(r.t.Context())
		return err
	}
}

func (r *rig) refused(tries int, at core.Time, id composed.ID, key string, try func() error) (core.Time, error) {
	was, store := r.holding(id), r.stored()
	accept := r.refuseCommits("%")
	defer accept()
	for i := 1; i <= tries; i++ {
		r.clock.Set(wall(at))
		if err := try(); err == nil || !strings.Contains(err.Error(), "the store refuses this commit") {
			return 0, fmt.Errorf("%w: try %d of %s, whose commit the store refuses, answered %v; want the refusal", errNotOnce, i, key, err)
		}
		if err := r.holding(id).same(was); err != nil {
			return 0, fmt.Errorf("after refusal %d of %s: %w", i, key, err)
		}
		if now := r.stored(); now != store {
			return 0, fmt.Errorf("%w: refusal %d of %s changed the store from %+v to %+v", errNotOnce, i, key, store, now)
		}
		r.t.Logf("try %d of %s at %d, its commit refused", i, key, at)
		at += limits.Runner
	}
	return at, nil
}

type storeMark struct {
	state      string
	projectNow core.Time
	subjectNow core.Time
	minted     core.EffectID
	spent      int
	outbox     string
}

func (r *rig) stored() storeMark {
	r.t.Helper()
	var m storeMark
	if err := r.pool.QueryRow(r.t.Context(), `select state::text, now from core_obligation_tables where core = $1 and project = $2`,
		workflowcore.Name, rigProject).Scan(&m.state, &m.projectNow); err != nil {
		r.t.Fatal(err)
	}
	if err := r.pool.QueryRow(r.t.Context(), `select now, minted from core_subjects where core = $1 and subject = $2`,
		workflowcore.Name, issueKey).Scan(&m.subjectNow, &m.minted); err != nil {
		r.t.Fatal(err)
	}
	m.spent = r.count(`select count(*) from core_events where core = $1 and subject = $2`, workflowcore.Name, issueKey)
	if err := r.pool.QueryRow(r.t.Context(), `select coalesce(string_agg(id::text || ' ' || kind, ', ' order by id), '') from outbox where issue = $1`,
		issueKey).Scan(&m.outbox); err != nil {
		r.t.Fatal(err)
	}
	return m
}

func (r *rig) sent(start queuedStart, at time.Time) record.OutboxRow {
	r.t.Helper()
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutSlot(ctx, tx, record.Slot{Issue: issueKey, AdmittedAt: at})
	})
	row, claimed := r.claim(start.ID, at)
	if !claimed {
		r.t.Fatalf("the outbox's lane could not claim start %d at %s", start.ID, at)
	}
	return row
}

func (r *rig) finish(row record.OutboxRow) error {
	return pgx.BeginFunc(r.t.Context(), r.pool, func(tx pgx.Tx) error {
		return record.NewStore().FinishLeasedOutbox(r.t.Context(), tx, row.ID, row.LeaseToken)
	})
}

func (h holding) onlyStart(t *testing.T) queuedStart {
	t.Helper()
	if len(h.starts) != 1 {
		t.Fatalf("the outbox queues the starts %+v; want the owed task's one", h.starts)
	}
	return h.starts[0]
}

func (r *rig) owedClaim(owed core.EffectID) string {
	r.t.Helper()
	var body []byte
	if err := r.pool.QueryRow(r.t.Context(), `select effect from core_effects where core = $1 and subject = $2 and id = $3`,
		workflowcore.Name, issueKey, owed).Scan(&body); err != nil {
		r.t.Fatalf("read the kept effect %d: %v", owed, err)
	}
	var f composed.WorkflowEffect
	if err := json.Unmarshal(body, &f); err != nil {
		r.t.Fatal(err)
	}
	return f.Workflow.Owe.Claim
}

func (r *rig) asked(key string, id core.EffectID) (core.Time, bool) {
	r.t.Helper()
	for _, row := range collect[struct{ Effects []byte }](r, `select effects from core_events where core = $1 and subject = $2 and key = $3`,
		workflowcore.Name, issueKey, key) {
		var effects []composed.WorkflowEffect
		if err := json.Unmarshal(row.Effects, &effects); err != nil {
			r.t.Fatal(err)
		}
		for _, f := range effects {
			if f.Part == composed.PartTable && f.Table.Kind == composed.AskPoint && f.Table.ID == id {
				return f.Table.At, true
			}
		}
	}
	return 0, false
}

var actKinds = map[string]record.OutboxKind{
	string(composed.PointWork):   record.OutboxKindNotice,
	string(composed.PointAlert):  record.OutboxKindDispatchMessage,
	string(composed.PointOutage): record.OutboxKindCoreOutage,
}

type queuedAct struct {
	ID      int64
	Payload []byte
}

func (q queuedAct) String() string { return fmt.Sprintf("%d %s", q.ID, q.Payload) }

func (r *rig) actRows(id composed.ID, kind record.OutboxKind) []queuedAct {
	r.t.Helper()
	ref := refOf(id)
	marker := issueObligationMarker(ref)
	var named []queuedAct
	for _, row := range collect[queuedAct](r, `select id, payload from outbox where issue = $1 and kind = $2 order by id`, issueKey, string(kind)) {
		var payload struct {
			Obligation *record.ObligationRef `json:"obligation"`
			Body       string                `json:"body"`
		}
		if err := json.Unmarshal(row.Payload, &payload); err != nil {
			r.t.Fatal(err)
		}
		if (payload.Obligation != nil && *payload.Obligation == ref) ||
			(kind == record.OutboxKindDispatchMessage && strings.Contains(payload.Body, marker)) {
			named = append(named, row)
		}
	}
	return named
}

func sameJSON(r *rig, a, b []byte) bool {
	r.t.Helper()
	var x, y any
	if err := json.Unmarshal(a, &x); err != nil {
		r.t.Fatal(err)
	}
	if err := json.Unmarshal(b, &y); err != nil {
		r.t.Fatal(err)
	}
	return reflect.DeepEqual(x, y)
}
