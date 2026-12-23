package workflow

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// clearHandoff empties the handoff a role reported for its previous phase — its commit, the
// Dispatch handoff record the daemon wrote of its report, that report and the session it was
// written for, its verdict and summary, and the review round's decision, which ends with the
// round — keeping its claim and the review rounds, when a transition starts it on a new phase. A
// role's recorded handoff is then
// always its current phase's: the implementer's round-1 commit cannot advance round 2, a reviewer
// starting round 2 or a tester starting a new round reads as not completed until it completes
// again (record.PhaseRow.Completed), a merger sent back has no summary until its next one, and no
// round inherits an earlier decision. The architect reports no handoff, so it has none to clear:
// its phases row holds only the entry it was handed work on (EnterArchitect), which no move
// between phases clears. The row cleared is role's row where w's task stands (phaseRowOn), so a
// step that runs again clears its own row and leaves the report of every other step of the role.
func (e *Engine) clearHandoff(ctx context.Context, tx pgx.Tx, issue record.Issue, w Walk, role claim.Role) error {
	if role == "" || role == claim.RoleArchitect {
		return nil
	}
	if role == claim.RoleReviewer {
		if err := e.clearLinkedDecisions(ctx, tx, issue.Key); err != nil {
			return err
		}
	}
	row, err := e.phaseRowOn(ctx, tx, issue, w, role)
	if err != nil {
		return err
	}
	// Nothing to clear is nothing to write.
	if handoffOf(row) == (phaseHandoff{}) {
		return nil
	}
	if recordsSteps(issue) && len(row.Reviews) == 0 && row.ReviewedHead != "" {
		prepared, err := reviewHistoryRow(ctx, tx, e.store, issue, w.Task, row, nil)
		if err != nil {
			return err
		}
		row.Reviews = prepared.Reviews
	}
	return e.store.PutPhase(ctx, tx, phaseHandoff{}.onto(row))
}

// clearLinkedDecisions empties the decision of a review round each pull request issue links holds
// of its own (record.PullRequest.ReviewDecision), as the reviewer's start on a new round empties
// the decision on its row (clearHandoff).
func (e *Engine) clearLinkedDecisions(ctx context.Context, tx pgx.Tx, issue string) error {
	links, err := e.store.PullRequestLinksOf(ctx, tx, issue)
	if err != nil {
		return err
	}
	for _, link := range links {
		if link.Refused != "" {
			continue
		}
		row, err := e.pullRequestRow(ctx, tx, link.Repo, link.Number)
		if err != nil {
			return err
		}
		if row == nil || row.Issue != issue || row.ReviewDecision == nil {
			continue
		}
		pr, err := e.pullRequest(ctx, tx, link.Repo, link.Number)
		if err != nil {
			return err
		}
		if pr == nil {
			continue
		}
		pr.ReviewDecision = nil
		if err := e.putPullRequest(ctx, tx, *pr); err != nil {
			return err
		}
	}
	return nil
}

// phaseHandoff is the handoff a role reported for one phase, which is the one list of the fields
// clearHandoff empties. Both halves of that clear are derived from this list: the write is the
// empty handoff put back on the row (onto), and the decision to write compares the handoff the
// row carries with that same empty one, so the fields cleared and the fields the decision stands
// on cannot drift apart. It is a struct of its own, and not record.PhaseRow, because the decision
// is a comparison and a phase row cannot be compared: the row holds the map of its backward moves
// (record.PhaseRow.BackwardMoves), and Go refuses == on a struct type that holds a map whatever
// its values are, two nil maps included.
type phaseHandoff struct {
	commit         string
	dispatchRecord string
	version        int
	report         string
	session        string
	verdict        string
	summary        string
	decision       *record.ReviewDecision
	completedAt    time.Time
}

// handoffOf is the handoff row carries.
func handoffOf(row record.PhaseRow) phaseHandoff {
	return phaseHandoff{commit: row.HandoffCommit, dispatchRecord: row.HandoffRecord, version: row.HandoffVersion,
		report: row.HandoffReport, session: row.HandoffSession, verdict: row.Verdict, summary: row.Summary, decision: row.Decision,
		completedAt: row.CompletedAt,
	}
}

// onto is row carrying h, with every other field of the row — its claim, its rounds and their
// counts — left as it stands.
func (h phaseHandoff) onto(row record.PhaseRow) record.PhaseRow {
	row.HandoffCommit, row.HandoffRecord, row.HandoffVersion = h.commit, h.dispatchRecord, h.version
	row.HandoffReport, row.HandoffSession = h.report, h.session
	row.Verdict, row.Summary, row.Decision = h.verdict, h.summary, h.decision
	row.CompletedAt = h.completedAt
	return row
}

func (e *Engine) enter(ctx context.Context, tx pgx.Tx, s *TaskScope, role claim.Role, work string, from phase.Phase,
	movedBack bool, awaiting *record.Awaiting, pull taskPull,
) (int64, string, error) {
	issue, w := s.issue, s.walk
	rows, err := e.store.Phases(ctx, tx, issue.Key)
	if err != nil {
		return 0, "", err
	}
	if role == claim.RoleArchitect {
		row := record.ArchitectRow(rows)
		row.Issue, row.Role = issue.Key, role
		row.Entry++
		row.EntryTask, row.EntryAwaiting, row.EntryRaisedAt = work, awaiting, e.now()
		if err := e.store.PutPhase(ctx, tx, row); err != nil {
			return 0, "", err
		}
		return row.Entry, row.EntryTask, nil
	}
	step, ok := standingStep(*s)
	if !ok {
		return 0, "", fmt.Errorf("raise the %s's entry on %s: task %q stands at no step a start runs (the task is held, its step waits for its agent, or no step runs where it stands), so no run would keep the entry",
			role, issue.Key, s.walk.Task)
	}
	// The run keeps the entry, so the step the start opens must be the role's: a role whose step is
	// not where the task stands (another role's step, or none the task gives it) raises nothing,
	// where the start would put its number on a run another role works.
	if place, placed := s.walk.runPlace(role); placed && place != step.place || s.walk.Stored && !placed {
		return 0, "", fmt.Errorf("raise the %s's entry on %s: task %q stands at %s %d, a step the %s does not work, so no run of the %s's would keep the entry",
			role, issue.Key, s.walk.Task, step.place.Kind, step.place.Place, role, role)
	}
	entries, err := e.store.EntryRuns(ctx, tx, []string{issue.Key})
	if err != nil {
		return 0, "", err
	}
	held, _ := record.RoleEntryRun(entries, issue.Key, role)
	entry := max(held.Entry.Entry, record.PhaseRowsEntry(rows, role)) + 1
	token, err := placeClaim(*s, s.workPhase())
	if err != nil {
		return 0, "", err
	}
	row, err := e.stepRunRow(ctx, tx, *s, rows, entries, record.TaskRowNow(rows, entries, issue.Key, s.walk.Task, role), role, token)
	if err != nil {
		return 0, "", err
	}
	row.Issue, row.Role = issue.Key, role
	if err := e.store.PutPhase(ctx, tx, row); err != nil {
		return 0, "", err
	}
	works := s.workPhase()
	sent, err := e.withBaseMergeRun(ctx, tx, issue, works, work)
	if err != nil {
		return 0, "", err
	}
	raised := row
	raised.Entry, raised.EntryTask, raised.Claim = entry, sent, token
	if recordsSteps(issue) {
		raised.ReviewedHead = raised.Reviews[token].Head
	}
	other, err := otherReviewForRound(ctx, tx, e.store, issue, works, s.plan, rows, raised)
	if err != nil {
		return 0, "", err
	}
	sent = namingTheReviewRound(sent, role, works, s.plan, raised, other)
	agent := claim.RoleAgentName(role)
	if place, placed := w.placeIn(works); placed {
		agent = agentOf(w, place)
	}
	// The new run can change the worker of role on this task without changing a claim's own role.
	// An issue whose key names no claim (recordsSteps) has no worker.
	var before claim.Token
	if recordsSteps(issue) {
		if before, err = e.taskWorkerOf(ctx, tx, *s, role); err != nil {
			return 0, "", err
		}
	}
	if err := e.baselineTold(ctx, tx, issue, w, agent, stepAgent(*s), token); err != nil {
		return 0, "", err
	}
	// Every entry a phase worker is handed is the start of a run of its step: a transition's start
	// and the promotion's start of a mid-phase member (StartPromotedWorker). The run keeps the
	// entry this start raised (record.RunEntry), the one record of it.
	if err := e.startStep(ctx, tx, s, step, token, record.RunEntry{Entry: entry, Task: sent, Given: work, GivenPull: pull.snapshot(), From: from, MovedBack: movedBack}, pull); err != nil {
		return 0, "", err
	}
	if token != before && e.cfg.PublishRoleHolders != nil {
		if err := e.cfg.PublishRoleHolders(ctx, tx, issue.Key, e.now()); err != nil {
			return 0, "", err
		}
	}
	return entry, sent, nil
}

// stepRunRow is the row an entry of role raises on issue, among rows, w being the walk of issue's
// run and now the role's row now on w's task (record.TaskRowNow): the row every read of role where
// w's task stands reads (roleRowIn), as it was found: the row the role's step there wrote in its
// earlier runs (record.RowOfTheStep) as it stands. The role's row of no step
// (record.RowOfNoStep), which stands for the step's row until the step's own row stands, is moved
// to the step (record.Store.MovePhaseToStep), so the role keeps one row. For a step's first run
// (record.NoRowOfTheStep) it is now with no handoff (phaseHandoff), stamped with the step, so the
// new row carries the counts of the role's rounds, and the row of the role's other step keeps its
// report. A reviewer's previous head belongs to its task alone.
func (e *Engine) stepRunRow(ctx context.Context, tx pgx.Tx, s TaskScope, rows []record.PhaseRow, entries []record.Run,
	now record.PhaseRow, role claim.Role, token claim.Token,
) (record.PhaseRow, error) {
	issue, w := s.issue, s.walk
	perAgent := recordsSteps(issue)
	var project string
	if perAgent {
		var err error
		if project, err = claim.ProjectToken(issue.Project); err != nil {
			return record.PhaseRow{}, err
		}
		if err := reviewHistoryRows(ctx, tx, e.store, issue, w.Task, role, rows, entries); err != nil {
			return record.PhaseRow{}, err
		}
	}
	row, place, found := roleRowIn(rows, w, role)
	switch found {
	case record.RowOfNoStep:
		row.StepTask, row.StepPlace = w.Task, place
		if err := e.store.MovePhaseToStep(ctx, tx, issue.Key, role, w.Task, place); err != nil {
			return record.PhaseRow{}, err
		}
	case record.NoRowOfTheStep:
		row = phaseHandoff{}.onto(now)
		row.StepTask, row.StepPlace = w.Task, place
		row.Reviews = nil
		row.ReviewedHead = ""
	case record.RowNow:
		return row, nil
	}
	if perAgent && token != "" && w.Stored {
		row.Issue, row.Role = issue.Key, role
		own, err := record.LatestReview(project, rows, row, token)
		if err != nil {
			return record.PhaseRow{}, err
		}
		if own.Head != "" && row.Reviews[token] != own {
			if row.Reviews, err = record.ReviewHistory(project, row); err != nil {
				return record.PhaseRow{}, err
			}
			if row.Reviews == nil {
				row.Reviews = make(map[claim.Token]record.ReviewRead, 1)
			}
			row.Reviews[token] = own
		}
		// The scalar may be the only surviving legacy data; entry text uses explicit history. A
		// legacy head no history credits (reviewHistoryRow: no review body names whose it was)
		// is kept, except where the latest ended run of the step that left it is another
		// agent's: that agent's head is never inherited.
		if own.Head != "" || len(row.Reviews) != 0 {
			row.ReviewedHead = own.Head
		} else if row.ReviewedHead != "" && leftByAnother(entries, issue.Key, w.Task, row, token) {
			row.ReviewedHead = ""
		}
	}
	return row, nil
}

// leftByAnother says whether the latest ended run of row's role at row's step of task on issue,
// among runs, ended at the head row holds and is the run of another claim than token: the run of
// another agent that left row's legacy head.
func leftByAnother(runs []record.Run, issue, task string, row record.PhaseRow, token claim.Token) bool {
	var latest record.Run
	found := false
	for _, run := range runs {
		if run.Ref.Issue() != issue || run.Ref.Task().String() != task || run.Ref.Kind() != record.PlaceStep ||
			run.Role != row.Role || run.Mark != record.RunEnded || row.StepPlace > 0 && run.Ref.Position() != row.StepPlace {
			continue
		}
		if !found || run.Ref.Starts() > latest.Ref.Starts() {
			latest, found = run, true
		}
	}
	return found && latest.Claim != token && latest.EndCommit == row.ReviewedHead
}

// EnterArchitect raises the phase entry a root's architect is handed on root, writes task as the
// work of that entry, the wait a person answered where a resume raises it (awaiting, enter) and
// the moment it was raised, and answers the number for the start that hands it
// (record.SuperviseRequest.Entry). A root's architect holds a row of the phases record exactly as
// every phase worker does, so what it was handed, what that work is and how long it has stood are
// read from the record rather than from the outbox row that carried it.
//
// It is the one way a root architect's entry is raised, and two starts that hand the architect
// work it was not on make it. StartArchitect does, for admission's promotion of a queued root
// (admit's LineQueuedRoot branch) and for the sweep's raise for an architect whose row names no
// entry, with the derivation's task and no wait, and the sweep derives that task again.
// ResumeAwaitedRoot does, for the resume of a root a person answered, with the task that names
// the answer and the wait it answers, from which the sweep renders that task again at its send.
// Each composes the architect's task itself and enqueues its start itself, because an
// architect's start waits for no admission slot, so neither writes through start or started, both
// of which are a phase worker's. The rule it is held to is enter's own, which is why it is one
// call and not a second implementation: it is made in the transaction that writes that start. The
// entry is raised by no move back (record.RunEntry.MovedBack is a worker's): the workflow core reads
// that mark when it takes a completion (rule 8 of its report), and the architect completes nothing
// there.
func (e *Engine) EnterArchitect(ctx context.Context, tx pgx.Tx, root record.Issue, task string, awaiting *record.Awaiting) (int64, error) {
	scope := noPlanScope(root)
	entry, _, err := e.enter(ctx, tx, &scope, claim.RoleArchitect, task, "", false, awaiting, taskPull{})
	return entry, err
}
