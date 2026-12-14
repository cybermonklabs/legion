package workflowcore

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// Carry gives f to its durable queue in tx, the apply's transaction, at runner time at: an owed
// task to the engine's start of its step (oweTask), the task of an entry a claim is behind through
// the engine's send of an owed entry (oweEntry), and a stop or a notice to the notice rows (tell).
// A refusal is answered in the apply's result (AnswerOf), and an obligation effect is kept for the
// composed step; neither is carried.
func (c Core) Carry(ctx context.Context, tx pgx.Tx, subject string, at core.Time, f workflow.Effect) error {
	switch f.Kind {
	case workflow.EffectOweTask:
		return c.oweTask(ctx, tx, subject, f.Owe)
	case workflow.EffectOweEntry:
		return c.oweEntry(ctx, tx, subject, f.Owe)
	case workflow.EffectStop, workflow.EffectNotice:
		return c.tell(ctx, tx, subject, at, f.Notice)
	}
	return nil
}

// owed is what a carrier reads of the issue and the task an effect names.
type owed struct {
	issue record.Issue
	line  line
	place record.TaskPlace
}

func (c Core) owedOn(ctx context.Context, tx pgx.Tx, subject, task string, place int64) (owed, error) {
	issue, err := c.store.Issue(ctx, tx, subject)
	if err != nil {
		return owed{}, err
	}
	if issue == nil {
		return owed{}, fmt.Errorf("carry an effect of %s: the record holds no such issue", subject)
	}
	stored, err := c.store.Plan(ctx, tx, subject, issue.Generation)
	if err != nil {
		return owed{}, err
	}
	l, ok := lineOf(linesOf(stored), task)
	if !ok {
		return owed{}, fmt.Errorf("carry an effect of task %s of %s: the plan holds no such task", task, subject)
	}
	return owed{issue: *issue, line: l, place: l.taskPlace(place)}, nil
}

// oweTask starts the step o owes through the engine's start of a move's step (Engine.StartStep),
// which composes the task from where the work stands and the report o carries, raises the entry,
// opens the run and queues the start. The report is the row the step before completed (handoffOf).
// The engine raises the entry by its own rule, and starts nothing where the step waits for its
// agent or for the join of its task's needs, which the core does not decide; the apply fails where
// the run the start opened is not the one o owes (raised), since the core's wait names that run.
func (c Core) oweTask(ctx context.Context, tx pgx.Tx, subject string, o workflow.Owe) error {
	on, err := c.owedOn(ctx, tx, subject, o.Task, o.Place)
	if err != nil {
		return err
	}
	if !on.line.planned {
		return fmt.Errorf("start task %s of %s at place %d: a run with no plan rows starts no step", o.Task, subject, o.Place)
	}
	handoff, from, err := c.handoffOf(ctx, tx, on, o.Report)
	if err != nil {
		return err
	}
	if err := c.flow.StartStep(ctx, tx, on.issue, o.Task, claim.Role(o.Role), handoff, from, o.MovedBack); err != nil {
		return err
	}
	return c.raised(ctx, tx, on, o)
}

// handoffOf is the phases row of h's role on on's task whose completion h is, newest first where two
// carry one report, and the phase of its place: the phase the move that owes the task left.
func (c Core) handoffOf(ctx context.Context, tx pgx.Tx, on owed, h workflow.Handoff) (record.PhaseRow, phase.Phase, error) {
	rows, err := c.store.Phases(ctx, tx, on.issue.Key)
	if err != nil {
		return record.PhaseRow{}, "", err
	}
	var found record.PhaseRow
	var place int64
	for _, row := range rows {
		if string(row.Role) != h.Role || row.StepTask != on.line.task.Task || !row.Completed() || row.HandoffVersion != int(h.Version) ||
			row.HandoffSession != h.Session || row.HandoffReport != h.Body || row.HandoffCommit != h.Head || row.Verdict != h.Verdict ||
			row.Summary != h.Summary {
			continue
		}
		at := on.line.rowPlace(row)
		if at != 0 && (place == 0 || row.CompletedAt.After(found.CompletedAt)) {
			found, place = row, at
		}
	}
	if place == 0 {
		return record.PhaseRow{}, "", fmt.Errorf("start the step after %s's report on task %s of %s: the record holds no completed row of that report",
			h.Role, on.line.task.Task, on.issue.Key)
	}
	return found, on.line.phases[place-1], nil
}

// raised fails unless the run of o's role at o's place that raised its latest entry there holds the
// entry o owes.
func (c Core) raised(ctx context.Context, tx pgx.Tx, on owed, o workflow.Owe) error {
	runs, err := c.store.EntryRuns(ctx, tx, []string{on.issue.Key})
	if err != nil {
		return err
	}
	at := on.place.StepPlace(o.Task)
	var entry int64
	for _, run := range runs {
		if run.Ref.Generation() == on.issue.Generation && run.Ref.Place() == at && string(run.Role) == o.Role && run.Entry.Entry > entry {
			entry = run.Entry.Entry
		}
	}
	if entry != o.Entry {
		return fmt.Errorf("start the %s's step at place %d of task %s of %s: the core owes entry %d, and the engine's start left that place's run at entry %d (0: no run, the step waits for its agent or for its task's join)",
			o.Role, o.Place, o.Task, on.issue.Key, o.Entry, entry)
	}
	return nil
}

// oweEntry sends the claim of the run o names the task of that run's entry, as the engine sends a
// claim behind its entry (Engine.SendOwedEntryOfStep), on the scope of o's task.
func (c Core) oweEntry(ctx context.Context, tx pgx.Tx, subject string, o workflow.Owe) error {
	on, err := c.owedOn(ctx, tx, subject, o.Task, o.Place)
	if err != nil {
		return err
	}
	runs, err := c.store.EntryRuns(ctx, tx, []string{subject})
	if err != nil {
		return err
	}
	at := on.place.StepPlace(o.Task)
	for _, run := range runs {
		if run.Ref.Generation() != on.issue.Generation || run.Ref.Place() != at || string(run.Role) != o.Role || run.Entry.Entry != o.Entry {
			continue
		}
		return c.flow.SendOwedEntryOfStep(ctx, tx, on.issue, record.RunningStep{Task: o.Task, Place: on.place, Role: run.Role}, run)
	}
	return fmt.Errorf("send entry %d of %s at place %d of task %s of %s: the record holds no run of it", o.Entry, o.Role, o.Place, o.Task, subject)
}

// tell queues n to the architect that owns the issue, naming the role and the phase of the place
// it is of: the outbox's notice routing reads that architect at delivery (record.OwningArchitect),
// the one n.To names at the step. A late report's stop and a pull request at another head are told
// in the notice kinds the engine tells them in: the stopped task's, and the missing pull request's.
func (c Core) tell(ctx context.Context, tx pgx.Tx, subject string, at core.Time, n workflow.Notice) error {
	on, err := c.owedOn(ctx, tx, subject, n.Task, n.Place)
	if err != nil {
		return err
	}
	var stands phase.Phase
	if n.Place >= 1 && n.Place <= int64(len(on.line.phases)) {
		stands = on.line.phases[n.Place-1]
	}
	row, err := record.NewOutboxRow(subject, record.Notice{Kind: noticeKind(n.Kind), Role: on.line.role(n.Place), Phase: stands, Reason: n.Why}, clockOf(at))
	if err != nil {
		return err
	}
	return c.store.Enqueue(ctx, tx, row)
}

func noticeKind(kind string) record.NoticeKind {
	switch kind {
	case workflow.NoticeLateReport:
		return "task-stopped"
	case workflow.NoticePullRequestAtOther:
		return "pull-request-missing"
	}
	return record.NoticeKind(kind)
}
