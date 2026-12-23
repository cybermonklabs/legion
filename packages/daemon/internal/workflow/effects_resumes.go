package workflow

import (
	"context"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func (e *Engine) restart(ctx context.Context, tx pgx.Tx, s TaskScope, role claim.Role, pull taskPull, told func(Standing) string, freshSession bool) error {
	if role == "" || role == claim.RoleArchitect {
		return nil
	}
	issue, w := s.issue, s.walk
	rows, err := e.store.Phases(ctx, tx, issue.Key)
	if err != nil {
		return err
	}
	if pull, err = e.readTaskPull(ctx, tx, s, pull); err != nil {
		return err
	}
	at, err := e.standingPart(ctx, tx, s, rows, pull)
	if err != nil {
		return err
	}
	entry, err := e.entryRunOn(ctx, tx, issue, w, role)
	if err != nil {
		return err
	}
	work := told(at)
	if entry.Entry.Entry != 0 {
		if err := e.store.GiveRunTask(ctx, tx, entry.Ref, work, pull.snapshot()); err != nil {
			return err
		}
	}
	sent, err := e.withBaseMergeRun(ctx, tx, issue, s.workPhase(), work)
	if err != nil {
		return err
	}
	return e.started(ctx, tx, s, role, sent, entry.Entry.Entry, startMarks{resend: true, freshSession: freshSession})
}

func (e *Engine) SendOwedEntry(ctx context.Context, tx pgx.Tx, s TaskScope, role claim.Role, run record.Run) error {
	if err := e.sendOwedEntry(ctx, tx, s, role, run, nil, startMarks{}); err != nil {
		return err
	}
	return e.holdSentWorker(ctx, tx, s, role, run.Claim, nil)
}

// the cutover's repair of a merger it left released (startSuspendedOwner) share, with the
// caller's marks (startMarks).
// That mark names how the start was queued, not the task: the text of an owed entry is
// composed in one place however the start is
// the boot's resume by rule and the merger cutover repair. Each sends work the record already
func (e *Engine) sendOwedEntry(ctx context.Context, tx pgx.Tx, s TaskScope, role claim.Role, run record.Run,
	rows []record.PhaseRow, marks startMarks) error {
	marks.roundNamed = run.Entry.Task != ""
	marks.reasserts = true
	work := run.Entry.Task
	if work == "" {
		var err error
		if work, err = e.resumeTaskFrom(ctx, tx, s.of(role), rows); err != nil {
			return err
		}
		if NamesTheRound(role) {
			at := s.at()
			if s.reviewOpen() {
				at = phase.Reviewing
			}
			if rows == nil {
				if rows, err = e.store.Phases(ctx, tx, s.issue.Key); err != nil {
					return err
				}
			}
			row := phaseRowIn(rows, s.issue, s.walk, role)
			row, err = reviewHistoryRow(ctx, tx, e.store, s.issue, s.walk.Task, row, []record.Run{run})
			if err != nil {
				return err
			}
			row = reviewRunRow(row, run)
			other, err := otherReviewForRound(ctx, tx, e.store, s.issue, at, s.plan, rows, row)
			if err != nil {
				return err
			}
			work, marks.roundNamed = namingReviewRun(work, role, at, s.plan, row, run, other), true
		}
	}
	if marks.retryReason != "" {
		work = strings.TrimSpace(work) + " Reason: " + strings.TrimSuffix(marks.retryReason, ".") + "."
	}
	return e.started(ctx, tx, s, role, work, run.Entry.Entry, marks)
}
