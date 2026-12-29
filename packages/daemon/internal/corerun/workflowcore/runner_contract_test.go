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
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func startAtTheEndOfItsStage(r *rig, report workflow.Report, f *runnerFault) error {
	id, at := opened(r, report)
	owed := core.EffectID(id.Episode)
	runner := r.built(f, r.clock, rigProject)
	was := r.holding(id)
	send := r.sent(was.onlyStart(r.t), wall(at))
	end := at + startStage
	r.clock.Set(wall(end))
	if n, err := runner.Sweep(r.t.Context()); n != 0 || err != nil {
		return fmt.Errorf("%w: at the end of the start's stage the sweep delivered %d, %v; want nothing due", errObligationMoved, n, err)
	}
	if err := r.holding(id).same(was); err != nil {
		return fmt.Errorf("at the end of the start's stage: %w", err)
	}
	if f != nil && f.resultLate {
		r.clock.Set(wall(end + runnerStep))
	}
	result, err := runner.Apply(r.t.Context(), issueKey, workflowcore.DeliveredKey(owed), workflowcore.Event(issueKey, workflow.NewDelivered(0, owed)))
	if err != nil || result.Repeat {
		return fmt.Errorf("%w: the result applied %+v, %v; want a first apply", errNotOnce, result, err)
	}
	if result.At != end {
		return fmt.Errorf("%w: the start's result came back at %d, the end of its stage, and applied at %d", errResultLate, end, result.At)
	}
	if ended := r.holding(id); ended.open || len(ended.live) != 0 ||
		slices.ContainsFunc(ended.kept, func(k keptEffect) bool { return k.ID == owed }) {
		return fmt.Errorf("%w: after its result the store holds entry %+v (open %t), live rows %+v and kept %+v; want the obligation ended",
			errNotOnce, ended.entry, ended.open, ended.live, ended.kept)
	}
	if err := r.finish(send); err != nil {
		return fmt.Errorf("%w: the lane's finish of the start: %w", errStartDropped, err)
	}
	return nil
}

func repeatIgnoredByItsReceiver(r *rig, report workflow.Report, f *runnerFault) error {
	id, at := opened(r, report)
	owed := core.EffectID(id.Episode)
	runner := r.built(f, r.clock, rigProject)
	start := r.holding(id).onlyStart(r.t)
	first := r.sent(start, wall(at))
	answered := at + turnSpan
	r.clock.Set(wall(answered))
	deliver := func() (corerun.Result[composed.WorkflowEffect], error) {
		return runner.Apply(r.t.Context(), issueKey, workflowcore.DeliveredKey(owed), workflowcore.Event(issueKey, workflow.NewDelivered(0, owed)))
	}
	result, err := deliver()
	if err != nil || result.Repeat {
		return fmt.Errorf("%w: the result applied %+v, %v; want a first apply", errNotOnce, result, err)
	}
	ended := r.holding(id)
	if ended.open || len(ended.live) != 0 {
		return fmt.Errorf("%w: after its result the store holds entry %+v (open %t) and live rows %+v; want the obligation ended",
			errNotOnce, ended.entry, ended.open, ended.live)
	}

	restart := answered + runnerStep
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
	r.clock.Set(wall(restart + turnSpan))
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
	retry, err := r.refused(1, at+turnSpan, id, implemented.Key, func() error {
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
	if ended := r.holding(id); ended.open || len(ended.live) != 0 ||
		slices.ContainsFunc(ended.kept, func(k keptEffect) bool { return k.ID == core.EffectID(id.Episode) }) {
		return fmt.Errorf("%w: after the retry the store holds entry %+v (open %t), live rows %+v and kept %+v; want the obligation ended",
			errNotOnce, ended.entry, ended.open, ended.live, ended.kept)
	}
	again, err := apply()
	if err != nil || !again.Repeat || again.At != result.At {
		return fmt.Errorf("%w: the report again applied %+v, %v; want the retry's answer, a repeat", errNotOnce, again, err)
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
	unspent func(composed.WorkflowEvent) bool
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
		at += runnerStep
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
