package record

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
)

// phaseColumns is the columns of a phases row as scanPhase reads them, in its order. The defect a
// failure's mark names is read while it is a reported defect of the row's issue: one failure key
// (PutKeyedDefect) can hold the fails of several steps of one work, whatever role or head each
// reported, and a new report on the row clears the mark (PutPhase).
const phaseColumns = `issue, role, claim, handoff_commit, pass, handoff_record, handoff_version, handoff_report, handoff_session, backward_moves, verdict, summary, decision, completed_at, entry, entry_task, entry_awaiting, entry_raised_at, reviewed_head, step_task, step_place, reviewed_heads,
	handoff_key, coalesce((select d.id from defects d where d.id = phases.main_failure_defect_id and d.issue = phases.issue
		and d.kind = 'defect'), 0),
	main_failure_generation, main_failure_entry, main_failure_attempt, main_failure_task, main_failure_place, main_failure_no_run,
	failed_tasks is not null, coalesce(failed_tasks, '{}'), coalesce(failed_tasks_report, '')`

// rowRunEntry is the highest entry the runs of the step of the phases row alias names raised:
// the runs its role works (runRoleSQL, Run.Role) at its task and place, the retro of the
// implementer's row of place 0 and the merge of the merger's, and 0 where none raised one or the
// row is of no step, whose task no run is of.
func rowRunEntry(alias string) string {
	return `coalesce((select max(run.entry) from step_starts run where run.issue = ` + alias + `.issue and ` + runRoleSQL("run") + ` = ` + alias + `.role
		and run.task = ` + alias + `.step_task and run.place = ` + alias + `.step_place
		and run.kind = case when ` + alias + `.step_place > 0 then '` + PlaceStep + `' when ` + alias + `.role = '` + string(claim.RoleMerger) + `' then '` + PlaceMerge + `' else '` + PlaceRetro + `' end), 0)`
}

// rowNowOrder is the order that puts first a role's row now among its phases rows named alias, as
// RoleRowNowRun picks it: the row of the step whose runs raised the role's highest entry
// (rowRunEntry), or, where the role's runs raised none above it, the row whose own entry, which a
// release before the runs held entries raised there, is highest (PhaseRowsEntry); of rows level on
// that, the later step, by task and then place. The statements that pick that row among many
// issues' rows order each issue's rows of a role by it, and so does the fold of a new generation
// (runStatements), which keeps that row of each role. The task is compared in the "C" collation,
// which is Go's byte order, the order RoleRowNowRun compares two tasks in: the database's own
// collation (en_US.utf8 in CI) passes over a hyphen at its first level, so it would put `a-c`
// above `ab` where Go puts it below, and the statements and RoleRowNowRun would pick different rows.
func rowNowOrder(alias string) string {
	return `greatest(` + alias + `.entry, ` + rowRunEntry(alias) + `) desc, ` + alias + `.step_task collate "C" desc, ` + alias + `.step_place desc`
}

// Phases is every phases row of issue: one row for each step a role ran of the issue's plan and
// the implementer's retro row beside them, and for an issue with no plan rows one row for each
// role, in the order of role, task and place.
func (s *Postgres) Phases(ctx context.Context, tx pgx.Tx, issue string) ([]PhaseRow, error) {
	rows, err := tx.Query(ctx, `select `+phaseColumns+` from phases
		where issue = $1 order by role, step_task, step_place`, issue)
	if err != nil {
		return nil, fmt.Errorf("list phases for %s: %w", issue, err)
	}
	defer rows.Close()
	phases := []PhaseRow{}
	for rows.Next() {
		phase, err := scanPhase(rows)
		if err != nil {
			return nil, fmt.Errorf("list phases for %s: %w", issue, err)
		}
		phases = append(phases, phase)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list phases for %s: %w", issue, err)
	}
	return phases, nil
}

// listedPhaseColumns is the columns of a phases row that AllPhases reads, in scanListedPhase's
// order: the columns the state route reads of a row (projection.Project, projection.Observe),
// with the step the row runs, its task and its place, which with the role's runs pick a role's row
// now among its rows (RoleRowNowRun), and the row's own entry, which the architect's row holds and a
// worker's row holds where a release before this one raised it.
const listedPhaseColumns = `issue, role, claim, handoff_commit, pass, handoff_record, handoff_version, backward_moves, decision, entry, step_task, step_place`

// AllPhases is the phases rows of project's issues, by issue, in one statement. Each issue's rows
// are the rows Phases answers for that issue, in the same order (by role, task and place), with
// the columns the state route reads (listedPhaseColumns): the issue, the role, the claim, the
// handoff commit, the pass, the handoff record and its version, the counts of the
// moves back, the review decision, the entry and the step the row runs, its task and its place.
// Every other field of a row is zero. An issue with no row has no
// entry, which reads as the empty list Phases answers for it. The state route reads it in place of
// one statement for each issue it lists.
//
// The database is shared by every project's daemon, and a row is keyed by an issue, so the
// project of a row is the project of the issue record it is keyed by: the statement keeps the
// rows whose issue is a record of project, as Assignments does, and reads no row of another
// project's issue.
func (s *Postgres) AllPhases(ctx context.Context, tx pgx.Tx, project string) (map[string][]PhaseRow, error) {
	rows, err := tx.Query(ctx, `select `+listedPhaseColumns+` from phases
		where issue in (select key from issues where project = $1) order by issue, role, step_task, step_place`, project)
	if err != nil {
		return nil, fmt.Errorf("list the phases of the issues of %s: %w", project, err)
	}
	defer rows.Close()
	phases := map[string][]PhaseRow{}
	for rows.Next() {
		phase, err := scanListedPhase(rows)
		if err != nil {
			return nil, fmt.Errorf("list the phases of the issues of %s: %w", project, err)
		}
		phases[phase.Issue] = append(phases[phase.Issue], phase)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list the phases of the issues of %s: %w", project, err)
	}
	return phases, nil
}

// ArchitectEntries reads the entry of the architect's phases row of each of issues, the moment it
// was raised, and whether a resume raised it (entry_awaiting holds a wait), in one statement,
// keyed by issue: the architect runs no step, so its one row is of no step (ArchitectRow). An
// issue whose architect has no row is simply absent, which every reader takes as the zero entry.
// entry_raised_at is null on a row no entry has been raised on (PutPhase), and reads back as the
// zero moment.
func (s *Postgres) ArchitectEntries(ctx context.Context, tx pgx.Tx, issues []string) (map[string]PhaseEntry, error) {
	entries := make(map[string]PhaseEntry, len(issues))
	if len(issues) == 0 {
		return entries, nil
	}
	rows, err := tx.Query(ctx, `select issue, entry, entry_raised_at, entry_awaiting is not null from phases
		where issue = any($1) and role = $2 and step_task = '' and step_place = 0`, issues, string(claim.RoleArchitect))
	if err != nil {
		return nil, fmt.Errorf("list the architect entries of %d issues: %w", len(issues), err)
	}
	defer rows.Close()
	for rows.Next() {
		var issue string
		var entry PhaseEntry
		var raisedAt *time.Time
		if err := rows.Scan(&issue, &entry.Entry, &raisedAt, &entry.Resumed); err != nil {
			return nil, fmt.Errorf("read an architect entry: %w", err)
		}
		if raisedAt != nil {
			entry.RaisedAt = raisedAt.UTC()
		}
		entries[issue] = entry
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list the architect entries of %d issues: %w", len(issues), err)
	}
	return entries, nil
}

const putWorkerPhaseSQL = `insert into phases (issue, role, claim, handoff_commit, pass, handoff_record, handoff_version, handoff_report, handoff_session, backward_moves, verdict, summary,
		decision, completed_at, entry, entry_task, entry_awaiting, entry_raised_at, entry_moved_back, entry_from, reviewed_head, step_task, step_place, reviewed_heads, handoff_key,
		failed_tasks, failed_tasks_report)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, false, null, $19, $20, $21, $22, $23, $25, $26)
		on conflict (issue, role, step_task, step_place) do update set claim = excluded.claim,
		handoff_commit = excluded.handoff_commit, pass = excluded.pass,
		handoff_record = excluded.handoff_record, handoff_version = excluded.handoff_version,
		handoff_report = excluded.handoff_report, handoff_session = excluded.handoff_session,
		main_failure_defect_id = case when phases.handoff_key = excluded.handoff_key
			and phases.handoff_commit = excluded.handoff_commit and phases.handoff_record = excluded.handoff_record
			and phases.handoff_version = excluded.handoff_version and phases.handoff_report = excluded.handoff_report
			and phases.handoff_session = excluded.handoff_session and phases.verdict = excluded.verdict
			and phases.summary = excluded.summary and phases.completed_at = excluded.completed_at
			and coalesce(phases.main_failure_defect_id, 0) = $24 then phases.main_failure_defect_id else null end,
		handoff_key = excluded.handoff_key,
		backward_moves = excluded.backward_moves, verdict = excluded.verdict,
		summary = excluded.summary, decision = excluded.decision,
		completed_at = excluded.completed_at, reviewed_head = excluded.reviewed_head, reviewed_heads = excluded.reviewed_heads,
		failed_tasks = excluded.failed_tasks, failed_tasks_report = excluded.failed_tasks_report`

const putArchitectPhaseSQL = putWorkerPhaseSQL + `, entry = excluded.entry, entry_task = excluded.entry_task, entry_awaiting = excluded.entry_awaiting,
		entry_raised_at = excluded.entry_raised_at, entry_moved_back = false, entry_from = null`

// PhasesOf is every phases row of each of issues, by issue, in one statement whatever the number
// of issues: each issue's rows are the rows Phases answers for it, in the same order (by role, task
// and place), every column among them, for a caller that must read the rows of many issues and may
// make no read for each (admit's readSteps, the promotion's read of its members' steps). An issue
// with no row has no entry, which reads as the empty list Phases answers for it, and no issues
// reads nothing: the query is not made. An error names how many issues the read was of and the
// first of them.
func (s *Postgres) PhasesOf(ctx context.Context, tx pgx.Tx, issues []string) (map[string][]PhaseRow, error) {
	phases := make(map[string][]PhaseRow, len(issues))
	if len(issues) == 0 {
		return phases, nil
	}
	describe := "list the phases of " + issues[0]
	if len(issues) > 1 {
		describe = fmt.Sprintf("list the phases of %d issues from %s", len(issues), issues[0])
	}
	rows, err := tx.Query(ctx, `select `+phaseColumns+` from phases
		where issue = any($1) order by issue, role, step_task, step_place`, issues)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", describe, err)
	}
	defer rows.Close()
	for rows.Next() {
		phase, err := scanPhase(rows)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", describe, err)
		}
		phases[phase.Issue] = append(phases[phase.Issue], phase)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("%s: %w", describe, err)
	}
	return phases, nil
}

// PutPhase writes phase as the row of its issue, its role and its step (StepTask, StepPlace), the
// key of a phases row, so the run of each step a role runs keeps a row of its own.
//
// The entry facts it writes on the architect's row alone, which runs no step and keeps its entry
// there (workflow's EnterArchitect): the number, its task, the wait a resume raised it on and the
// moment, and no move back and no phase moved from, since no move raises the architect's entry. A
// phase worker's entry is its run's (RunEntry, workflow's enter), so a worker's row keeps the
// entry columns as they stand, which only a release before this one wrote (PhaseRowsEntry), and a
// worker's row it inserts holds none.
func (s *Postgres) PutPhase(ctx context.Context, tx pgx.Tx, phase PhaseRow) error {
	var decision []byte
	if phase.Decision != nil {
		var err error
		if decision, err = json.Marshal(phase.Decision); err != nil {
			return fmt.Errorf("put %s phase on %s: encode the review decision: %w", phase.Role, phase.Issue, err)
		}
	}
	// backward_moves is not null and defaults to the empty object, so a row with no move counted
	// yet holds '{}' rather than null: a nil or empty map is written as that same empty object,
	// which is what scanPhase reads back as nil.
	backwardMoves := []byte("{}")
	if len(phase.BackwardMoves) > 0 {
		var err error
		if backwardMoves, err = json.Marshal(phase.BackwardMoves); err != nil {
			return fmt.Errorf("put %s phase on %s: encode the backward move counts: %w", phase.Role, phase.Issue, err)
		}
	}
	reviews := []byte("{}")
	if len(phase.Reviews) > 0 {
		var err error
		if reviews, err = json.Marshal(phase.Reviews); err != nil {
			return fmt.Errorf("put %s phase on %s: encode the agents' reviewed heads: %w", phase.Role, phase.Issue, err)
		}
	}
	// Entry timestamps and waits are nullable; a phase worker stores them on its run instead.
	architect := phase.Role == claim.RoleArchitect
	var entry int64
	var entryTask string
	var raisedAt any
	var awaiting []byte
	if architect {
		entry, entryTask = phase.Entry, phase.EntryTask
		if !phase.EntryRaisedAt.IsZero() {
			raisedAt = phase.EntryRaisedAt
		}
		if phase.EntryAwaiting != nil {
			var err error
			if awaiting, err = json.Marshal(phase.EntryAwaiting); err != nil {
				return fmt.Errorf("put %s phase on %s: encode the wait the entry's resume answers: %w", phase.Role, phase.Issue, err)
			}
		}
	}
	statement := putWorkerPhaseSQL
	if architect {
		statement = putArchitectPhaseSQL
	}
	// failed_tasks is null for a row that keeps no record of its report's failed tasks (nil) and
	// an array, the empty one among them, for a report whose list the row keeps; its stamp names the
	// report that list belongs to (PhaseRow.FailedTasksReport), null beside no list.
	var failedTasks, failedReport any
	if phase.FailedTasks != nil {
		failedTasks, failedReport = phase.FailedTasks, phase.FailedTasksReport
	}
	tag, err := tx.Exec(ctx, statement,
		phase.Issue, string(phase.Role), string(phase.Claim), phase.HandoffCommit, phase.Pass, phase.HandoffRecord, phase.HandoffVersion, phase.HandoffReport, phase.HandoffSession,
		backwardMoves, phase.Verdict, phase.Summary, decision, phase.CompletedAt,
		entry, entryTask, awaiting, raisedAt, phase.ReviewedHead, phase.StepTask, phase.StepPlace, reviews,
		phase.HandoffKey, phase.MainFailureDefectID, failedTasks, failedReport,
	)
	if err != nil {
		return fmt.Errorf("put %s phase on %s: %w", phase.Role, phase.Issue, err)
	}
	noteRowsWritten(ctx, tag)
	return nil
}

// LinkMainFailureDefect only marks the report still held at the source row, and only with a
// defect actually recorded for that issue: the defect of the failure's key, which another step's
// fail of the same work may have recorded first, at another role or head. It runs in the
// transaction that records or finds that defect.
func (s *Postgres) LinkMainFailureDefect(ctx context.Context, tx pgx.Tx, issue Issue, role claim.Role, source MainFailureSource, defectID int64) error {
	if issue.Generation > maxInt64 || source.ReportKey == "" || source.Place < 0 || source.StepPlace < 0 || source.Entry < 0 || source.Attempt < 0 || defectID <= 0 {
		return fmt.Errorf("link main failure of %s: invalid source or defect", issue.Key)
	}
	tag, err := tx.Exec(ctx, `update phases p set main_failure_defect_id = $6, main_failure_generation = $7,
		main_failure_entry = $8, main_failure_attempt = $9, main_failure_task = $10, main_failure_place = $11, main_failure_no_run = $12
		where p.issue = $1 and p.role = $2 and p.step_task = $3 and p.step_place = $4 and p.handoff_key = $5
		and exists (select 1 from issues i where i.key = p.issue and i.generation = $7)
		and exists (select 1 from defects d where d.id = $6 and d.issue = p.issue and d.kind = 'defect')`,
		issue.Key, string(role), source.StepTask, source.StepPlace, source.ReportKey, defectID,
		int64(issue.Generation), source.Entry, source.Attempt, source.Task, source.Place, source.NoRun)
	if err != nil {
		return fmt.Errorf("link main failure of %s: %w", issue.Key, err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("link main failure of %s: the source report or defect no longer stands", issue.Key)
	}
	noteRowsWritten(ctx, tag)
	return nil
}

// MovePhaseToStep writes task and place on role's row of no step on issue, where the role has one,
// and writes nothing where it has none. Where a row of that step stands beside it, which no entry
// leaves, the primary key refuses the move, so the entry fails rather than leave a second row of
// the role beside the step's.
func (s *Postgres) MovePhaseToStep(ctx context.Context, tx pgx.Tx, issue string, role claim.Role, task string, place int) error {
	tag, err := tx.Exec(ctx, `update phases set step_task = $3, step_place = $4
		where issue = $1 and role = $2 and step_task = '' and step_place = 0`,
		issue, string(role), task, place)
	if err != nil {
		return fmt.Errorf("move the %s's row of no step on %s to step %d of task %s: %w", role, issue, place, task, err)
	}
	noteRowsWritten(ctx, tag)
	return nil
}

func scanPhase(row scanner) (PhaseRow, error) {
	var phase PhaseRow
	var role, token string
	var decision, backwardMoves, awaiting, reviews []byte
	var raisedAt *time.Time
	var failedKnown bool
	var failedTasks []string
	if err := row.Scan(&phase.Issue, &role, &token, &phase.HandoffCommit, &phase.Pass, &phase.HandoffRecord, &phase.HandoffVersion, &phase.HandoffReport, &phase.HandoffSession,
		&backwardMoves, &phase.Verdict, &phase.Summary, &decision, &phase.CompletedAt,
		&phase.Entry, &phase.EntryTask, &awaiting, &raisedAt, &phase.ReviewedHead, &phase.StepTask, &phase.StepPlace, &reviews,
		&phase.HandoffKey, &phase.MainFailureDefectID, &phase.MainFailureGeneration, &phase.MainFailureEntry, &phase.MainFailureAttempt,
		&phase.MainFailureTask, &phase.MainFailurePlace, &phase.MainFailureNoRun, &failedKnown, &failedTasks, &phase.FailedTasksReport); err != nil {
		return PhaseRow{}, err
	}
	if failedKnown {
		phase.FailedTasks = append([]string{}, failedTasks...)
	}
	if raisedAt != nil {
		phase.EntryRaisedAt = raisedAt.UTC()
	}
	phase.CompletedAt = phase.CompletedAt.UTC()
	var err error
	if phase.Decision, err = decodeDecision(decision); err != nil {
		return PhaseRow{}, err
	}
	if awaiting != nil {
		phase.EntryAwaiting = &Awaiting{}
		if err = json.Unmarshal(awaiting, phase.EntryAwaiting); err != nil {
			return PhaseRow{}, fmt.Errorf("decode the wait the entry's resume answers: %w", err)
		}
	}
	if phase.BackwardMoves, err = decodeBackwardMoves(backwardMoves); err != nil {
		return PhaseRow{}, err
	}
	if !bytes.Equal(reviews, []byte("{}")) {
		if err := json.Unmarshal(reviews, &phase.Reviews); err != nil {
			return PhaseRow{}, fmt.Errorf("decode the agents' reviewed heads: %w", err)
		}
		if len(phase.Reviews) == 0 {
			phase.Reviews = nil
		}
	}
	phase.Role, phase.Claim = claim.Role(role), claim.Token(token)
	return phase, nil
}

// scanListedPhase is scanPhase for a row read with listedPhaseColumns (AllPhases): the same scan of
// each column it reads, and the zero value in every field of a column it does not read.
func scanListedPhase(row scanner) (PhaseRow, error) {
	var phase PhaseRow
	var role, token string
	var decision, backwardMoves []byte
	if err := row.Scan(&phase.Issue, &role, &token, &phase.HandoffCommit, &phase.Pass, &phase.HandoffRecord, &phase.HandoffVersion,
		&backwardMoves, &decision, &phase.Entry, &phase.StepTask, &phase.StepPlace); err != nil {
		return PhaseRow{}, err
	}
	var err error
	if phase.Decision, err = decodeDecision(decision); err != nil {
		return PhaseRow{}, err
	}
	if phase.BackwardMoves, err = decodeBackwardMoves(backwardMoves); err != nil {
		return PhaseRow{}, err
	}
	phase.Role, phase.Claim = claim.Role(role), claim.Token(token)
	return phase, nil
}

// decodeDecision is a phases row's decision column as the row holds it: nil for a null column,
// which is a row no review has decided.
func decodeDecision(column []byte) (*ReviewDecision, error) {
	if column == nil {
		return nil, nil
	}
	decision := &ReviewDecision{}
	if err := json.Unmarshal(column, decision); err != nil {
		return nil, fmt.Errorf("decode the review decision: %w", err)
	}
	return decision, nil
}
