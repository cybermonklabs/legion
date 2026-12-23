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

// SendOwedEntry sends role the work of the entry its run stands on, at that entry, for a claim
// that is behind it. run is that run, read by the caller: the admission pass weighs the claim
// against the entry of the open run of the role's step and hands it here, so the run the rule was
// weighed against is the run whose work is sent (admit's owedEntryRoles).
//
// The run's entry task is that work (record.RunEntry.Task): the text the transition composed and
// wrote on the run in the same transaction as the number it raised (enter), so it is sent as it
// stands, but for its working copy line, which every send of a worker's task writes again for the
// repository the process it goes to works (WorkingCopyAtSend).
//
// A run carrying no task is sent the phase's resume task instead (ResumeTask), which says to carry
// the work on rather than beginning it. Two runs are in that state: one the upgrade to the entry
// left with no task, since the release before it recorded none, and one a re-admission reset
// (Engine.ClearGeneration). The reviewer's resume task names its round from the reviewer's row
// where the task stands and the run's entry (namingTheReviewRound).
//
// It is exported for admission, which repairs a slot whose worker has no task with it
// (resumeSlottedWorkers) and sweeps the claims left behind their role's entry: every other way
// back into a phase is a transition with a task of its own. Its start carries no mark, which is
// what a sweep's and a ready's start carry; a door that marks its start calls sendOwedEntry. The
// worker another role's open merge holds is held with the work (holdSentWorker), as a worker a
// move starts is; the ready of a launch holds it itself and sends through sendOwedEntry.
func (e *Engine) SendOwedEntry(ctx context.Context, tx pgx.Tx, s TaskScope, role claim.Role, run record.Run) error {
	if err := e.sendOwedEntry(ctx, tx, s, role, run, nil, startMarks{}); err != nil {
		return err
	}
	return e.holdSentWorker(ctx, tx, s, role, run.Claim, nil)
}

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
			if !e.keepsOneCommit(s.walk, role) {
				row, err = reviewHistoryRow(ctx, tx, e.store, s.issue, s.walk.Task, row, []record.Run{run})
				if err != nil {
					return err
				}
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
