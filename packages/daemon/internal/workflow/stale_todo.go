package workflow

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

const staleTodoKeptLine = "workflow: a controller turn's todo of a closed member is its own next change's stale todo write; the record keeps its close"

const consumedTodoKeptLine = "workflow: a controller turn's todo of a closed member carries no status change past its record; the record keeps its close"

const unprovenTodoLine = "workflow: a controller turn's todo of a closed member proves no stale write; the mirror's todo holds its parent"

func (e *Engine) keepStaleTodo(ctx context.Context, tx pgx.Tx, observed []intake.IssueStatus) error {
	for _, status := range observed {
		if status.Source == nil {
			continue
		}
		if err := e.keepStaleTodoReading(ctx, tx, status.Key, *status.Source); err != nil {
			return err
		}
	}
	return nil
}

func (e *Engine) keepStaleTodoReading(ctx context.Context, tx pgx.Tx, key string, source intake.TodoSource) error {
	issue, err := e.store.Issue(ctx, tx, key)
	if err != nil || issue == nil {
		return err
	}
	reading, change := source.Reading, source.Change
	if reading.Key != key || !record.ClosedMemberTodo(*issue, reading.Status, reading.Seq) || source.LinksAfter > issue.LastDispatchSeq {
		return nil
	}
	if change == nil || !change.Changed || change.Seq <= 0 || change.Seq > reading.Seq {
		e.logOnCommit(ctx, unprovenTodoLine, "issue", key, "seq", reading.Seq, "recorded", issue.LastDispatchSeq, "reason", "no status change at or below the reading")
		return nil
	}
	if consumedTodoSource(*issue, *change) {
		if err := e.recordOwnWrite(ctx, tx, *issue, reading); err != nil {
			return err
		}
		e.logOnCommit(ctx, consumedTodoKeptLine, "issue", key, "seq", reading.Seq, "source_seq", change.Seq, "recorded", issue.LastDispatchSeq)
		return nil
	}
	id, err := e.markedTodoWitness(ctx, tx, *issue, *change)
	if err != nil {
		return err
	}
	if id == nil {
		e.logOnCommit(ctx, unprovenTodoLine, "issue", key, "seq", reading.Seq, "recorded", issue.LastDispatchSeq,
			"source_seq", change.Seq, "write", change.WriteID, "reason", "no kept identity of the issue's own next change proves the change")
		return nil
	}
	if err := e.recordOwnWrite(ctx, tx, *issue, reading); err != nil {
		return err
	}
	if id.MatchedSeq == 0 {
		if err := e.store.MatchStatusWrite(ctx, tx, id.WriteID, change.Seq); err != nil {
			return err
		}
	}
	e.logOnCommit(ctx, staleTodoKeptLine, "issue", key, "seq", reading.Seq, "source_seq", change.Seq, "write", id.WriteID,
		"recorded", issue.LastDispatchSeq)
	return nil
}

func consumedTodoSource(issue record.Issue, change intake.StatusChange) bool {
	return issue.Outdates(record.EventSeq, change.Seq) && issue.Phase == phase.Done && issue.Status == record.DoneStatus
}

func (e *Engine) markedTodoWitness(ctx context.Context, tx pgx.Tx, issue record.Issue, change intake.StatusChange) (*record.StatusWriteID, error) {
	if change.WriteID == "" || issue.Phase != phase.Done || issue.Status != record.DoneStatus || issue.NextChange != 0 {
		return nil, nil
	}
	id, err := e.store.StatusWriteByID(ctx, tx, change.WriteID)
	if err != nil || id == nil || id.Issue != issue.Key || id.ReadSeq >= change.Seq || id.MatchedSeq != 0 && id.MatchedSeq != change.Seq {
		return nil, err
	}
	return id, nil
}
