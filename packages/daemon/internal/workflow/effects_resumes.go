package workflow

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// restart starts the phase worker of a phase entry the issue never left: the architect's or the
// operator's retry of a held phase, which puts the issue back in the phase its worker's claim
// failed in, with a task of its own that names the retry's reason. It hands the role the entry
// that row already names, raising none, because the entry is the one the worker is still on: a
// claim whose task went unconfirmed keeps it (the outbox delivers no second copy of a task its
// claim still works), and a completion of it would otherwise be refused for an entry nothing
// ever delivered, for good.
// Carrying the row's own number rather than nothing keeps the fence live for a worker the retry
// does start afresh: its start names that entry, so a later entry of the same phase still refuses
// this one's completion. A retry told not to resume the claim's recorded session passes that on,
// freshSession, and only the operator's `legion claims retry --fresh-session` does
// (record.SuperviseRequest's FreshSession).
//
// The start is marked a resend (record.SuperviseRequest.ResendEntry), because it hands the role
// the work of the entry its row already names: a claim that confirmed that entry's last task and
// whose turn then ended holds that entry as its given one and no pending delivery, so the entry
// test alone would decline the retry's task and relaunch the worker with no prompt
// (supervise.Machine.queue). Its task is told as start's is, from the standing it reads only for
// a worker it starts.
//
// The retry's task is written on that row first, as the task the role was given for that entry in
// the issue's generation, as it was composed (record.PhaseRow.Given, record.GivenTask), beside the
// text the entry was raised with, which it leaves as the transition wrote it, or empty where a
// generation's clear emptied it (record.PhaseRow.EntryTask): that text is what a claim behind the
// entry is sent again (sendOwedEntry), and the reviewer's round reads it (namingTheReviewRound,
// reviewedCommitStays). The given task keeps the retry's task on the record once the outbox row
// and the claim's pending delivery that carried it are gone, so the admission pass's stop of a
// parent whose start has not reached its worker, or whose worker is in the middle of its phase,
// holds it, after the turn that took it has ended too (entryWork, StopForChildren). The start
// sends it decorated: with the base-merge sentence where the issue is a parent in testing
// (withBaseMergeRun) and, for the reviewer, the round's sentences the queue adds (queuedRow). So a
// held start keeps neither, and the return decorates it once.
//
// Where the start begins its worker's working copy is started's one rule, as for every start of a
// phase worker: the branch of a next change until the start there has run in the generation.
//
// s is the scope of the held task the retry releases. The phases rows are read once, for the
// standing's text (standingText, which a step's text reads them for) and the role's row, since
// nothing between the two writes.
func (e *Engine) restart(ctx context.Context, tx pgx.Tx, s TaskScope, role claim.Role, told func(Standing) string, freshSession bool) error {
	if role == "" || role == claim.RoleArchitect {
		return nil
	}
	issue, w := s.issue, s.walk
	rows, err := e.store.Phases(ctx, tx, issue.Key)
	if err != nil {
		return err
	}
	pr, err := e.scopePullRequestRow(ctx, tx, s)
	if err != nil {
		return err
	}
	pull, links, err := e.pullRequestText(ctx, tx, s, pr)
	if err != nil {
		return err
	}
	at, err := standingText(issue, e.cfg.WorkspaceDir, w, rows, pull)
	if err != nil {
		return err
	}
	at.links = links
	row := phaseRowIn(rows, issue, w, role)
	work := told(at)
	row.Given = record.GivenTask{Task: work, Entry: row.Entry, Generation: issue.Generation}
	if err := e.store.PutPhase(ctx, tx, row); err != nil {
		return err
	}
	sent, err := e.withBaseMergeRun(ctx, tx, issue, work)
	if err != nil {
		return err
	}
	return e.started(ctx, tx, s, role, sent, row.Entry, startMarks{resend: true, freshSession: freshSession})
}

// SendOwedEntry sends role the work the entry of its phases row names, at that entry, for a claim
// that is behind it. row is that row, read by the caller: the admission pass weighs the claim
// against the entry it names and hands it here, so the row the rule was weighed against is the
// row whose work is sent and the rows are read once (admit's owedEntryRoles).
//
// The row's EntryTask is that work: the text the transition composed and wrote in the same
// transaction as the number it raised (enter), so it is sent as it stands, but for its working
// copy line, which every send of a worker's task writes again for the repository the process it
// goes to works (WorkingCopyAtSend).
//
// A row carrying no task is sent the phase's resume task instead (ResumeTask), which says to
// carry the work on rather than beginning it. Two rows are in that state: one the upgrade to the
// entry left with no task, since the release before it recorded none, and one a re-admission
// reset (Engine.ClearGeneration). The reviewer's resume task names its round from row
// (namingTheReviewRound), so the queue reads the phases rows no second time.
//
// It is exported for admission, which repairs a slot whose worker has no task with it
// (resumeSlottedWorkers) and sweeps the claims left behind their role's entry: every other way
// back into a phase is a transition with a task of its own. Its start carries no mark, which is
// what a sweep's and a ready's start carry; a door that marks its start calls sendOwedEntry. The
// worker another role's open merge holds is held with the work (holdSentWorker), as a worker a
// move starts is; the ready of a launch holds it itself and sends through sendOwedEntry.
func (e *Engine) SendOwedEntry(ctx context.Context, tx pgx.Tx, s TaskScope, role claim.Role, row record.PhaseRow) error {
	if err := e.sendOwedEntry(ctx, tx, s, role, row, nil, startMarks{}); err != nil {
		return err
	}
	return e.holdSentWorker(ctx, tx, s.issue, s.plan, role, nil)
}

// sendOwedEntry is the send SendOwedEntry makes before its hold, and the one the ready of a launch
// (readyWorkerTask), which holds the worker itself, the builder of the boot's resume by rule and of
// the cutover's repair of a merger the `awaiting_merge` cutover left released (resume.go's
// startSuspendedOwner) and the silence repair (silence.go's repairSilence) share, with the marks
// of the door the start comes through (startMarks). A mark names that door and not the task's
// text, so what a claim behind its entry is sent is composed in one place however the start is
// made, and the boot's resume of a claim the daemon suspended goes on telling the outbox whose
// launch budget is at risk. workers is the issue's phases rows where the caller read them in this
// fact (the ready's), nil for none, which the resume task of a row that stores no task is composed
// from (resumeTaskFrom), so the ready reads the rows once.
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
func (e *Engine) sendOwedEntry(ctx context.Context, tx pgx.Tx, s TaskScope, role claim.Role, row record.PhaseRow,
	workers *stepWorkers, marks startMarks) error {
	marks.roundNamed = row.EntryTask != ""
	marks.reasserts = true
	work := row.EntryTask
	if work == "" {
		var err error
		if work, err = e.resumeTaskFrom(ctx, tx, s, workers); err != nil {
			return err
		}
		// The reviewer's resume task names its round from row, as the queue would name it from a
		// read of its own (queuedRow, ReviewerTask): the reviewer's row and the phase the issue
		// stands in as the record holds it. Each caller hands s's issue at the phase its step runs
		// as (IssueAtStep), so the standing phase is read here.
		if role == claim.RoleReviewer {
			standing, err := e.store.Issue(ctx, tx, s.issue.Key)
			if err != nil {
				return err
			}
			var at phase.Phase
			if standing != nil {
				at = standing.Phase
			}
			work, marks.roundNamed = namingTheReviewRound(work, role, at, row), true
		}
	}
	marks.workers = workers
	return e.started(ctx, tx, s, role, work, row.Entry, marks)
}
