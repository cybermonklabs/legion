package workflow

import (
	"context"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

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

// sendOwedEntry is the send SendOwedEntry makes before its hold, and the one the ready of a launch
// (readyWorkerTask), which holds the worker itself, the builder of the boot's resume by rule and of
// the cutover's repair of a merger the `awaiting_merge` cutover left released (resume.go's
// startSuspendedOwner) and the silence repair (silence.go's repairSilence) share, with the marks
// of the door the start comes through (startMarks). A mark names that door and not the task's
// text, so what a claim behind its entry is sent is composed in one place however the start is
// made, and the boot's resume of a claim the daemon suspended goes on telling the outbox whose
// launch budget is at risk. run is the run whose entry the claim is behind. rows is the issue's
// phases rows the caller already read, or nil to read them here if the resume needs them.
// Only an explicit retry updates the saved task and pull selection. Sending an explanation
// for a previously owed start does not change the run.
//
// Every start it writes is a re-assertion (startMarks.reasserts), whichever door it came
// through: the admission pass's sweep of the claims behind their entry, on every pass and on the
// sweep of its own each minute, its repair of a slot whose worker has no task, readyWorkerTask,
// the boot's resume by rule, the cutover's repair and the silence repair. Each of them sends work the record already
// owes the role — the entry and its task were written by the fact that raised the number, and
// that fact marked the issue moved where it wrote them (enter's two callers, start and
// StartPromotedWorker, both come through started as news of the issue) — so the movement is the
// fact that created the entry and not each delivery of it. R3 counts the daemon's own
// re-assertions as no movement (dispatch://INFRA-2560), and these must be among them: the minute
// sweep alone would otherwise reset a stuck tree's quiet time sixty times an hour, and the
// measure would never reach the bound on the stop it most needs to see. It is set here, once,
// rather than by each door, so no door can send an owed entry as news.
//
// Where the start begins its worker's working copy is started's one rule, which no door names:
// the branch of a next change until the start there has run in the generation.
func (e *Engine) sendOwedEntry(ctx context.Context, tx pgx.Tx, s TaskScope, role claim.Role, run record.Run,
	rows []record.PhaseRow, marks startMarks) error {
	marks.roundNamed = run.Entry.Task != ""
	marks.reasserts = true
	work := run.Entry.Task
	givenPull := run.Entry.GivenPull
	if work == "" {
		// Use the same step and pull request for the resume text and the saved retry selection.
		view := s.of(role)
		pull, err := e.readTaskPull(ctx, tx, view, taskPull{})
		if err != nil {
			return err
		}
		givenPull = pull.snapshot()
		work, err = e.resumeTaskOn(ctx, tx, view, rows, pull)
		if err != nil {
			return err
		}
		if work, err = e.withBaseMergeRun(ctx, tx, view.issue, view.workPhase(), work); err != nil {
			return err
		}
		// The resume task of the reviewer, and of a review step of a role of the deployment or of
		// the plan, names its round at the phase the task stands at, reviewing where the reviewer's
		// step runs at a join (TaskScope.reviewOpen).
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
	if marks.resendReason != "" {
		// The reason is a sentence of the daemon's line after the owner's part (ownersText), so the
		// line end that closes that part stays and the send-time rewrite of a later text of the
		// task (WithTaskText, SentTask) still finds the part.
		work = strings.TrimRight(work, " ") + " Reason: " + strings.TrimSuffix(marks.resendReason, ".") + "."
		if marks.saveRetry {
			if err := e.store.GiveRunTask(ctx, tx, run.Ref, work, givenPull); err != nil {
				return err
			}
		}
	}
	return e.started(ctx, tx, s, role, work, run.Entry.Entry, marks)
}
