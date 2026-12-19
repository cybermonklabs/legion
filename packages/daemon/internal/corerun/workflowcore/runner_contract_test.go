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

// refusedTries is how many commits in a row the store refuses in the case of a store that refuses
// commits for a time: more than one, so a runner that keeps the obligation through one refusal and
// loses it at its retry is caught.
const refusedTries = 3

// startAtTheEndOfItsStage is a start at the end of its stage (R10; R7's start allowance s, s/2 a
// stage). The lane claims the owed task's start at the report's commit, its send, and the worker's
// session takes its whole stage to start, so the start's result, the task delivered, comes back s/2
// after the send. Meanwhile the sweep r after the work point tells the owner, and the obligation is
// kept through the stage: its entry, deadline and later points, the kept effect and the queued
// start. The result applies once, at its arrival, before the alert point, and ends the
// obligation; the lane then finishes the start, and the later points deliver nothing. f.change and
// f.resultLate are the runner's.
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
		// The daemon sweeps on while the runner holds the result, so the issue is alerted first.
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

// repeatIgnoredByItsReceiver is a receiver ignoring a repeat (R8's effect result). The lane sends
// the owed task's start at the report's commit, and its result, n after the send, ends the
// obligation; the daemon stops before the lane finishes the start's row. Started again r later, the
// lane claims the same row again, the effect repeated under its identity, and the repeat's result
// reaches its receiver n after that send: the composed core's apply under the key the owed effect
// names (DeliveredKey), which is the daemon's next hop after the outbox's start
// (internal/daemon/workflow.go, owedTaskDelivered). The core answers it as the first apply, a
// repeat, and nothing of the store changes. The first send's finish, late, finds the row held by
// the repeat's lease and finishes nothing, and the lane's finish under the repeat's lease ends the
// row. The outbox's start itself and the supervisor it hands the repeat to are internal/daemon's,
// which this package does not run.
// f.change is the runner's.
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
	if n, err := r.boot(runner, 1); n != 0 || err != nil {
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

// sourceTimeKept is the nearest path of the production runner to R8's accepted event, "The runner
// stores each input event with its source time, and gives it its runner time": a point event, the
// runner's own input, whose source time is its point. The apply that opens the obligation keeps the
// point it asks (its ask_point effect, stored with that apply's key in core_events), and the sweep r
// after the point applies the point's event under a key naming that point
// (point:<project>:<kind>:<episode>:<point>:<subject>), at
// its runner time. So the store holds the event's source time, its point, and its runner time, r
// later. It does not show the source time of an event from outside the runner, a report, a result
// or a restart: the runner stores none (core_events keeps the key, the runner time and the effects,
// and the adapter's At writes the runner time over the event's own), which
// TestRunnerStoresEachEventsSourceTime holds on branch infra-6532/source-time-test. f.change is the
// runner's, the open's included.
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

// refusedForATime is a store that refuses commits for a time (R9's input; R8's commit): the work
// point's event, tried at the point and again r after each refusal, each try inside the outbox's
// backoff of the row's failed run before it (fault.Backoff: 1, 2 and 4 s), is refused at commit
// refusedTries times in a row. Each refusal changes nothing; once the store accepts, the next try
// applies the event once, at its own runner time: the core's step, then the owner told. f.change is
// the runner's.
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

// refusedReport is a refused commit of a worker's report (R8's commit), not of a point's event: the
// implementer's report of the owed step, taken before its task's delivery, which closes the
// obligation as advanced, n after the report that opened it. The store refuses its commit once,
// which keeps the obligation, its kept effect and its queued start, spends no key and queues
// nothing; the retry r later applies the report once and ends the obligation, and the report again
// is answered as that apply. The task's pull request stands open at the report's commit, so the
// report moves the task on. f.change is the runner's.
func refusedReport(r *rig, report workflow.Report, f *runnerFault) error {
	id, at := opened(r, report)
	r.seedPullRequest(record.PullRequest{State: record.PullRequestOpen, HeadSHA: "c2"})
	runner := r.built(f, r.clock, rigProject)
	implemented := workflow.Report{Key: "handoff:LEGION-208:7:7:7:implementer:implementing:default:0:1:c2:", Claim: r.owedClaim(core.EffectID(id.Episode)),
		Role: "implementer", Task: "default", Generation: 7, Serving: 7, Entry: 1, Commit: "c2",
		Body: `{"head":"c2"}`, Write: workflow.WriteWritten, Record: "rec-implement", Version: 1, Session: "ses-implementer"}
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

// refusedPoint is a refused commit of a later point's event (R8's commit): the events of the
// points before p apply first, each r after its point or 1 ms before the next where that comes
// sooner (soleSweep); then p's event, tried at p, is refused once, which keeps the obligation as
// those left it; the retry r later, or 1 ms before the next point where that comes sooner (the
// alert point is r before the outage point), applies it once, and the step acts on it. f.change is
// the runner's.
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
		// before's points are p's and those after it: the points before p were delivered.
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
			queued.alert++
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

// restartBetweenActAndResult is a restart between a table effect and its result (R8's effect
// result), for each act of the table in turn: the sweep r after the point queues its act in the
// outbox (the owner's notice, the alert, the outage item's join, each naming the
// obligation), and the lane claims it, its send; the daemon stops before the send's result and
// starts again r later. The restarted runner still holds the obligation as the act left it and the
// act's row as it was queued. Once the stopped daemon's lease lapses the lane claims the same row
// again, the act repeated under its identity. The first send's finish, late, finds the row held by
// the repeat's lease and finishes nothing; the repeat's result, the lane's finish under its lease,
// ends the row once, and no sweep queues the act again. The alert point is r before the outage
// point (INFRA-6532 R7, version of 2026-12-19), so the sweep r after the alert point delivers both
// and queues both acts, and the restart and the lease's lapse take both rows through together
// (pointGroups). f.change is the runner's.
func restartBetweenActAndResult(r *rig, report workflow.Report, f *runnerFault) error {
	id, _ := opened(r, report)
	was := r.holding(id)
	runner := r.built(f, r.clock, rigProject)
	for i, group := range pointGroups(was.points) {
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
		if n, err := r.boot(runner, i+1); n != 0 || err != nil {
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

// downtimeAcrossEveryPoint is one downtime across several points (R8's recovery and downtime): the
// runner, up r before the work point and finding nothing due, is down across the work, alert
// and outage points and started again r after the outage point, at the deadline. The one boot's
// sweep delivers the three points' events in their order, each at the restart's runner time, and
// the step acts on each: the owner told, the issue alerted and the outage item joined, in that
// order; the obligation keeps its identity, owner, creation and deadline, and no event applies
// twice. f.change is the runner's.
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
	n, err := r.boot(runner, 1)
	if err != nil {
		return fmt.Errorf("the boot after the three points: %w", err)
	}
	if n != len(points) {
		return fmt.Errorf("%w: the one boot after the %d points delivered %d events; want each point's", errPointMissed, len(points), n)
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
	if queued := r.acts(id); queued != (acts{owner: 1, alert: 1, outage: 1}) {
		return fmt.Errorf("%w: after the boot the acts queued are %+v; want each once", errNotOnce, queued)
	}
	return nil
}

// downtimeCountsWhenTheRestartIsRefused is downtime that counts as time where the boot moves no
// stored time (R8's recovery and downtime). The runner, up r before the work point, is down across
// it and started again r after it; the store refuses the commit of the boot's restart apply to the
// issue, which the daemon logs and sweeps on past (internal/daemon/workflow.go, restartCore), so the
// issue's table's stored time stays at the open, before the downtime. The outbox's first sweep still
// delivers the work point's event, at the restart's runner time. downtimeKeeps cannot show this:
// there the restart's apply moves the stored time to the restart before the sweep, so a sweep that
// reads only the stored time (RF4 of the acceptance review) passes it. f.sweepClock is the clock
// the boot's outbox and runner read.
func downtimeCountsWhenTheRestartIsRefused(r *rig, report workflow.Report, f *runnerFault) error {
	id, openedAt := opened(r, report)
	was := r.holding(id)
	work := was.point(r.t, composed.PointWork)
	runner := r.built(f, r.clock, rigProject)
	r.clock.Set(wall(work.Due - limits.Runner))
	if n, err := runner.Sweep(r.t.Context()); n != 0 || err != nil {
		return fmt.Errorf("r before the work point the sweep delivered %d, %v; want nothing due", n, err)
	}
	restart := work.Due + limits.Runner
	r.clock.Set(wall(restart))
	runner = r.started(f)
	subjects, err := runner.subjects(r.t.Context())
	if err != nil || !slices.Contains(subjects, issueKey) {
		return fmt.Errorf("%w: it holds the subjects %v, %v; want %s", errNotOwned, subjects, err, issueKey)
	}
	accept := r.refuseCommits("boot:%")
	for _, subject := range subjects {
		if _, err := runner.Apply(r.t.Context(), subject, "boot:LEGION:1", workflowcore.Event(subject, workflow.NewRestart(0))); err == nil ||
			!strings.Contains(err.Error(), "the store refuses this commit") {
			r.t.Fatalf("the boot's restart of %s, whose commit the store refuses, answered %v; want the refusal", subject, err)
		}
	}
	accept()
	if stored := r.stored().tableNow; stored != openedAt {
		r.t.Fatalf("after the refused restart the issue's table's stored time is %d; want the open's %d", stored, openedAt)
	}
	sweeper := runner
	if f != nil && f.sweepClock != nil {
		sweeper = r.built(f, f.sweepClock(r), rigProject)
	}
	if n, err := sweeper.Sweep(r.t.Context()); n != 1 || err != nil {
		return fmt.Errorf("%w: the boot's sweep after its refused restart delivered %d, %v; want the work point's event", errPointMissed, n, err)
	}
	if err := r.pointApplied(work, restart, composed.OwnerNotice); err != nil {
		return fmt.Errorf("%w: %w", errPointMissed, err)
	}
	if err := r.holding(id).acted(was, composed.PointWork); err != nil {
		return fmt.Errorf("after the boot: %w", err)
	}
	if queued := r.acts(id); queued != (acts{owner: 1}) {
		return fmt.Errorf("%w: after the boot the acts queued are %+v; want the owner told once", errNotOnce, queued)
	}
	return nil
}

// built is the daemon of project on clock: the production runner (workflowcore.Runner over a new
// adapter), or, where f changes it, the production adapter with f's change (changedCore), each
// built afresh as a daemon started again builds it.
func (r *rig) built(f *runnerFault, clock corerun.Clock, project string) *rigDaemon {
	if f == nil || f.change == nil {
		return r.daemonOf(workflowcore.Runner(r.facts, r.adapter()), project, clock)
	}
	c := &changedCore{ComposedCore: workflowcore.Composed(r.adapter())}
	f.change(r, c)
	return r.daemonOf(corerun.NewComposed[composed.WorkflowState, composed.WorkflowEvent, composed.WorkflowEffect](r.facts, c, c), project, clock)
}

// changedCore is the production runner's adapter (workflowcore.Composed) with what a control
// changes: each field set replaces the method it names, and each left nil keeps the adapter's.
type changedCore struct {
	workflowcore.ComposedCore
	step func(ctx context.Context, tx pgx.Tx, subject string, s composed.WorkflowState, e composed.WorkflowEvent) (
		composed.WorkflowState, []composed.WorkflowEffect, error)
	// unspent answers the events whose keys the runner leaves unspent.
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

// dropsResults is a runner that drops each result of a start it carried: its step answers a
// delivery with nothing.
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

// actsOnRepeats is a receiver that keeps no record of the results it took: it leaves a delivery's
// key unspent, so the same result applies again.
func actsOnRepeats(_ *rig, c *changedCore) { c.unspent = delivered }

// asksPointsAtRunnerTime is a runner that stores the runner time as a point event's source time: it
// asks each point at the runner time of the apply that asks it, not at the point's own time.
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

// takesPointsOutside is a runner that takes a point's core_point row out of the outbox in a
// transaction of its own once the point's event has applied, after its last carrier, outside the
// commit that the store may refuse. It keeps the point through its first kept tries, so
// takesPointsOutside(1) loses it at its first retry.
func takesPointsOutside(kept int) func(*rig, *changedCore) {
	return func(r *rig, c *changedCore) {
		tries := 0
		var take func() error
		c.pointEvent = func(ctx context.Context, tx pgx.Tx, p corerun.Point) (composed.WorkflowEvent, bool, error) {
			event, due, err := c.ComposedCore.PointEvent(ctx, tx, p)
			if err == nil && due {
				if tries++; tries > kept {
					take = func() error {
						_, err := r.pool.Exec(r.t.Context(), `delete from outbox where kind = 'core_point' and project = $1 and issue = $2
							and (payload->>'id')::bigint = $3`, p.Project, p.Issue, p.ID)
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

// settlesReportsOutside is a runner that takes a report's settle of an owed task out of the store in
// a transaction of its own, outside the apply that the store may refuse: it deletes the kept effect
// of each task the report's step no longer owes.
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

// dropsActsAtRestart is a runner whose restart drops the table's acts still queued, as if they lived
// in memory: its step, given the restart, deletes in the restart's apply the issue's outbox rows of
// the acts that name an obligation.
func dropsActsAtRestart(_ *rig, c *changedCore) {
	c.step = func(ctx context.Context, tx pgx.Tx, subject string, s composed.WorkflowState, e composed.WorkflowEvent) (
		composed.WorkflowState, []composed.WorkflowEffect, error,
	) {
		if e.Part == composed.PartWorkflow && e.Workflow.Kind == workflow.EventRestart {
			kinds := []string{string(record.OutboxKindNotice), string(record.OutboxKindControllerNotice), string(record.OutboxKindCoreOutage)}
			if _, err := tx.Exec(ctx, `delete from outbox where issue = $1 and kind = any($2::text[]) and payload->'obligation' is not null`,
				subject, kinds); err != nil {
				return composed.WorkflowState{}, nil, err
			}
		}
		return c.ComposedCore.ComposedStep(ctx, tx, subject, s, e)
	}
}

// deliversOnlyTheFirstPoint is a runner whose sweep delivers only the first point due: past it, it
// answers each point's event not due.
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

// swept is a try of the daemon's outbox running its due points, which answers its error alone.
func swept(r *rig, runner *rigDaemon) func() error {
	return func() error {
		_, err := runner.Sweep(r.t.Context())
		return err
	}
}

// refused has the store refuse, tries times in a row, the commit of try, which applies the one event
// of key: the first at runner time at and each next r later. Each refusal must leave the obligation
// id as it stood and the rest of the store as it stood, key unspent among it. It answers the runner
// time of the try after them, once the store accepts again.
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

// storeMark is what an apply writes beside the obligation's own rows: the issue's table and its
// time, the project's outage row, the issue's runner time and last minted id, the keys spent, and
// the issue's outbox rows.
type storeMark struct {
	table      string
	tableNow   core.Time
	outage     string
	subjectNow core.Time
	minted     core.EffectID
	spent      int
	outbox     string
}

func (r *rig) stored() storeMark {
	r.t.Helper()
	var m storeMark
	if err := r.pool.QueryRow(r.t.Context(), `select t.state::text, t.now, p.state::text from core_issue_tables t
		join core_obligation_tables p on p.core = t.core and p.project = t.project
		where t.core = $1 and t.project = $2 and t.issue = $3`,
		workflowcore.Name, rigProject, issueKey).Scan(&m.table, &m.tableNow, &m.outage); err != nil {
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

// sent is the lane's send of start at at: its claim of the row (record.Store.ClaimRow). The start
// waits for the issue's admission slot (SuperviseRequest.NeedsSlot): admitted, the issue's worker
// runs, as R7's row of a task owed to a running worker has it.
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

// finish is the lane's end of the run of row under the lease it claimed it with
// (record.Store.FinishLeasedOutbox): the row's result.
func (r *rig) finish(row record.OutboxRow) error {
	return pgx.BeginFunc(r.t.Context(), r.pool, func(tx pgx.Tx) error {
		return record.NewStore().FinishLeasedOutbox(r.t.Context(), tx, row.ID, row.LeaseToken)
	})
}

// onlyStart is the one start the outbox queues in h, which the case's premise needs.
func (h holding) onlyStart(t *testing.T) queuedStart {
	t.Helper()
	if len(h.starts) != 1 {
		t.Fatalf("the outbox queues the starts %+v; want the owed task's one", h.starts)
	}
	return h.starts[0]
}

// owedClaim is the claim the kept effect owed owes its task to.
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

// asked is the time the apply of key asked point id at (its ask_point effect, stored with the key in
// core_events), and whether it asked it.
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

// actKinds is the outbox kind each point's act is queued as (composedCore's carryTable): the alert
// point's alert is an alert-class controller notice row, which the outbox gives the alert route.
var actKinds = map[string]record.OutboxKind{
	string(composed.PointWork):   record.OutboxKindNotice,
	string(composed.PointAlert):  record.OutboxKindControllerNotice,
	string(composed.PointOutage): record.OutboxKindCoreOutage,
}

type queuedAct struct {
	ID      int64
	Payload []byte
}

func (q queuedAct) String() string { return fmt.Sprintf("%d %s", q.ID, q.Payload) }

// actRows is each outbox row of kind of the issue that names the obligation id, in order.
func (r *rig) actRows(id composed.ID, kind record.OutboxKind) []queuedAct {
	r.t.Helper()
	ref := refOf(id)
	var named []queuedAct
	for _, row := range collect[queuedAct](r, `select id, payload from outbox where issue = $1 and kind = $2 order by id`, issueKey, string(kind)) {
		var payload struct {
			Obligation *record.ObligationRef `json:"obligation"`
		}
		if err := json.Unmarshal(row.Payload, &payload); err != nil {
			r.t.Fatal(err)
		}
		if payload.Obligation != nil && *payload.Obligation == ref {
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
