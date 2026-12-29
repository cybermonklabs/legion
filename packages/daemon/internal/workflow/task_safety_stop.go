package workflow

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

type independentStopKey struct{}

type independentStop struct {
	issue   string
	partial bool
}

// WithIndependentStop selects the ordered replay, from complete history, of a stop of the independent
// root issue. The caller has validated that history and supplies its custody marks (WithTaskStopMarks).
// A stop receipt spares only the issue that has it, and a root that already left is not left again, so
// neither keeps an issue beneath from its own release. Each issue keeps the stop actor its custody
// names, and a session's stop claims no receipt on the root itself.
func WithIndependentStop(ctx context.Context, issue string) context.Context {
	return context.WithValue(ctx, independentStopKey{}, independentStop{issue: issue})
}

func independentStopOf(ctx context.Context, issue string) (independentStop, bool) {
	stop, ok := ctx.Value(independentStopKey{}).(independentStop)
	if !ok || stop.issue != issue {
		return independentStop{}, false
	}
	return stop, true
}

// ApplyTaskSafetyStop applies a readable stop of an independent root whose history is not settled.
// It releases what the ordered replay of the same event (WithIndependentStop) would, but claims no
// stop receipt and records no Dispatch observation, so that replay can still settle both.
func (e *Engine) ApplyTaskSafetyStop(ctx context.Context, tx pgx.Tx, issue record.Issue, fact intake.DispatchIssue) error {
	ctx = context.WithValue(ctx, independentStopKey{}, independentStop{issue: issue.Key, partial: true})
	return e.stopIndependentRoot(ctx, tx, issue, fact)
}

func (e *Engine) stopIndependentRoot(ctx context.Context, tx pgx.Tx, issue record.Issue, fact intake.DispatchIssue) error {
	in := record.StopInput{Issue: issue.Key, By: issue.Key, Cause: record.StopLabelRemoved, BySeq: labelStopSeq(fact),
		LeaveStatus: labelRemovedLeave, SparesIssue: true}
	parks, holds := fact.StatusChanged && stopsWork(fact.Status), true
	if parks {
		in.Cause, in.BySeq, in.LeaveStatus = record.StopBacklog, stopSeq(fact), fact.Status
		holds = fact.PersonActor != "" || controllerStatusWrite(fact)
	}
	left := !taskStopMarked(ctx, issue.Key) &&
		(issue.Phase == phase.Done || issue.StoppedBy != "" && parks && issue.Status == fact.Status)
	if !left {
		if left, err := e.labelRemoved(ctx, tx, issue, fact); err != nil || left {
			return err
		}
	}
	if !left && parks {
		if taken, err := e.verificationPark(ctx, tx, issue, fact); err != nil || taken {
			return err
		}
		if ClosedHere(issue) {
			return e.keepStatus(ctx, tx, issue, fact)
		}
		if err := e.store.DropStatusWrites(ctx, tx, issue.Key); err != nil {
			return err
		}
		return e.leaveHolding(ctx, tx, issue, fact.Status, movedBy(fact), holds, in.BySeq)
	}
	if holds {
		if _, err := e.fenceStop(ctx, tx, issue.Key, in); err != nil {
			return err
		}
	}
	_, err := e.ApplyStop(ctx, tx, issue, in)
	return err
}
