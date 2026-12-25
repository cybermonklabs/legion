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

func (e *Engine) clearHandoff(ctx context.Context, tx pgx.Tx, issue record.Issue, w Walk, role claim.Role, pull taskPull) error {
	if role == "" || role == claim.RoleArchitect {
		return nil
	}
	if role == claim.RoleReviewer {
		s, err := e.scopeOf(ctx, tx, issue, w.Task)
		if err != nil {
			return err
		}
		s.walk = w
		if err := e.startReviewRoundOn(ctx, tx, s, pull, false); err != nil {
			return err
		}
	}
	row, err := e.phaseRowOn(ctx, tx, issue, w, role)
	if err != nil {
		return err
	}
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
	cleared := phaseHandoff{}.onto(row)
	if role == claim.RoleReviewer {
		cleared.Decision = row.Decision // startReviewRoundOn has already projected the new round.
	}
	return e.store.PutPhase(ctx, tx, cleared)
}

// StartReviewRound gives the next round its own start and, for a rejoin, the person's
// approval that the core kept for the reviewer's report.
func (e *Engine) StartReviewRound(ctx context.Context, tx pgx.Tx, issue record.Issue, task string, rejoin bool) error {
	return e.startReviewRound(ctx, tx, issue, task, taskPull{}, rejoin)
}

func (e *Engine) startReviewRound(ctx context.Context, tx pgx.Tx, issue record.Issue, task string, pull taskPull, rejoin bool) error {
	s, err := e.scopeOf(ctx, tx, issue, task)
	if err != nil {
		return err
	}
	return e.startReviewRoundOn(ctx, tx, s, pull, rejoin)
}

func (e *Engine) startReviewRoundOn(ctx context.Context, tx pgx.Tx, s TaskScope, pull taskPull, rejoin bool) error {
	if !pull.read {
		own, err := e.scopePullRequestRow(ctx, tx, s)
		if err != nil {
			return err
		}
		pull = readPull(own)
	}
	reviewer, err := e.phaseRowOn(ctx, tx, s.issue, s.walk, claim.RoleReviewer)
	if err != nil {
		return err
	}
	entry, err := e.entryRunOn(ctx, tx, s.issue, s.walk, claim.RoleReviewer)
	if err != nil {
		return err
	}
	pulls, err := e.roundPullsOn(ctx, tx, s, pull.row)
	if err != nil {
		return err
	}
	at := e.now()
	prior := reviewRoundStart(s, entry)
	if !prior.Before(at) {
		// The decision being migrated belongs to the old round even when both
		// boundaries have the same clock reading.
		prior = at.Add(-time.Microsecond)
	}
	if err := e.adoptReviewRound(ctx, tx, reviewer, pulls, prior); err != nil {
		return err
	}
	var held record.HeldReviewApproval
	if d := reviewer.Decision; rejoin && d != nil && d.Person && d.State == "approved" {
		held = record.HeldReviewApproval{Author: d.Author, Head: d.Head}
	}
	if s.plan != nil {
		if err := e.store.SetReviewRoundStart(ctx, tx, s.issue.Key, s.issue.Generation, s.walk.Task, at, held); err != nil {
			return err
		}
	}
	// Notice metadata is for the old round even if the new round selects the same review.
	if reviewer.Decision != nil {
		reviewer.Decision = nil
		if err := e.store.PutPhase(ctx, tx, reviewer); err != nil {
			return err
		}
	}
	for i := range pulls.others {
		row := &pulls.others[i]
		if row.ReviewDecision == nil {
			continue
		}
		row.ReviewDecision = nil
		if err := e.store.SetLinkedReviewDecision(ctx, tx, row.Repo, row.Number, nil); err != nil {
			return err
		}
	}
	_, err = e.writeReviewProjection(ctx, tx, s, &reviewer, &pulls, reviewCountScope{
		start: at, held: held, appLogin: e.cfg.ReviewAppLogin,
		commentReviews: e.cfg.CommentReviews, waitingToStart: true,
	})
	return err
}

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

func handoffOf(row record.PhaseRow) phaseHandoff {
	return phaseHandoff{commit: row.HandoffCommit, dispatchRecord: row.HandoffRecord, version: row.HandoffVersion,
		report: row.HandoffReport, session: row.HandoffSession, verdict: row.Verdict, summary: row.Summary, decision: row.Decision,
		completedAt: row.CompletedAt,
	}
}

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
	var before claim.Token
	if recordsSteps(issue) {
		if before, err = e.taskWorkerOf(ctx, tx, *s, role); err != nil {
			return 0, "", err
		}
	}
	if err := e.baselineTold(ctx, tx, issue, w, agent, stepAgent(*s), token); err != nil {
		return 0, "", err
	}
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
		if own.Head != "" || len(row.Reviews) != 0 {
			row.ReviewedHead = own.Head
		} else if row.ReviewedHead != "" && leftByAnother(entries, issue.Key, w.Task, row, token) {
			row.ReviewedHead = ""
		}
	}
	return row, nil
}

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

func (e *Engine) EnterArchitect(ctx context.Context, tx pgx.Tx, root record.Issue, task string, awaiting *record.Awaiting) (int64, error) {
	scope := noPlanScope(root)
	entry, _, err := e.enter(ctx, tx, &scope, claim.RoleArchitect, task, "", false, awaiting, taskPull{})
	return entry, err
}
