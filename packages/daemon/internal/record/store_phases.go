package record

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelock"
	"github.com/jackc/pgx/v5"
)

const phaseColumns = `issue, role, claim, handoff_commit, pass, handoff_record, handoff_version, handoff_report, handoff_session, backward_moves, verdict, summary, decision, completed_at, entry, entry_task, entry_awaiting, entry_raised_at, reviewed_head, step_task, step_place, reviewed_heads`

const phasesByIssueSQL = `select ` + phaseColumns + ` from retained_phases
	where issue = any($1) order by issue, role, step_task, step_place`

func rowRunEntry(alias string) string {
	return `coalesce((select max(run.entry) from retained_runs run where run.issue = ` + alias + `.issue and ` + runRoleSQL("run") + ` = ` + alias + `.role
		and run.task = ` + alias + `.step_task and run.place = ` + alias + `.step_place
		and run.kind = case when ` + alias + `.step_place > 0 then '` + PlaceStep + `' when ` + alias + `.role = '` + string(claim.RoleMerger) + `' then '` + PlaceMerge + `' else '` + PlaceRetro + `' end), 0)`
}

func rowNowOrder(alias string) string {
	return `greatest(` + alias + `.entry, ` + rowRunEntry(alias) + `) desc, ` + alias + `.step_task collate "C" desc, ` + alias + `.step_place desc`
}

func (s *Postgres) Phases(ctx context.Context, tx pgx.Tx, issue string) ([]PhaseRow, error) {
	rows, err := tx.Query(ctx, `select `+phaseColumns+` from retained_phases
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

const listedPhaseColumns = `issue, role, claim, handoff_commit, pass, handoff_record, handoff_version, backward_moves, decision, entry, step_task, step_place`

func (s *Postgres) AllPhases(ctx context.Context, tx pgx.Tx, project string) (map[string][]PhaseRow, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	return listPhases(ctx, tx, "the issues of "+project, "in (select key from issues where project = $1)", project)
}

// ListedPhasesOfIssue reads of one issue what AllPhases reads of a project: Phases also reads each whole handoff report.
func (s *Postgres) ListedPhasesOfIssue(ctx context.Context, tx pgx.Tx, issue string) (map[string][]PhaseRow, error) {
	return listPhases(ctx, tx, issue, "= $1", issue)
}

func listPhases(ctx context.Context, tx pgx.Tx, what, issue, arg string) (map[string][]PhaseRow, error) {
	rows, err := tx.Query(ctx, `select `+listedPhaseColumns+` from retained_phases
		where issue `+issue+` order by issue, role, step_task, step_place`, arg)
	if err != nil {
		return nil, fmt.Errorf("list the phases of %s: %w", what, err)
	}
	defer rows.Close()
	phases := map[string][]PhaseRow{}
	for rows.Next() {
		phase, err := scanListedPhase(rows)
		if err != nil {
			return nil, fmt.Errorf("list the phases of %s: %w", what, err)
		}
		phases[phase.Issue] = append(phases[phase.Issue], phase)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list the phases of %s: %w", what, err)
	}
	return phases, nil
}

func (s *Postgres) ArchitectEntries(ctx context.Context, tx pgx.Tx, issues []string) (map[string]PhaseEntry, error) {
	entries := make(map[string]PhaseEntry, len(issues))
	if len(issues) == 0 {
		return entries, nil
	}
	rows, err := tx.Query(ctx, `select issue, entry, entry_raised_at, entry_awaiting is not null from retained_phases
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
		decision, completed_at, entry, entry_task, entry_awaiting, entry_raised_at, entry_moved_back, entry_from, reviewed_head, source, reviewed_heads)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, false, null, $19, row($20::text, $21::integer)::retained_phase_source, $22)
		on conflict (issue, role, source) do update set claim = excluded.claim,
		handoff_commit = excluded.handoff_commit, pass = excluded.pass,
		handoff_record = excluded.handoff_record, handoff_version = excluded.handoff_version,
		handoff_report = excluded.handoff_report, handoff_session = excluded.handoff_session,
		backward_moves = excluded.backward_moves, verdict = excluded.verdict,
		summary = excluded.summary, decision = excluded.decision,
		completed_at = excluded.completed_at, reviewed_head = excluded.reviewed_head, reviewed_heads = excluded.reviewed_heads`

const putArchitectPhaseSQL = putWorkerPhaseSQL + `, entry = excluded.entry, entry_task = excluded.entry_task, entry_awaiting = excluded.entry_awaiting,
		entry_raised_at = excluded.entry_raised_at, entry_moved_back = false, entry_from = null`

func (s *Postgres) PhasesOf(ctx context.Context, tx pgx.Tx, issues []string) (map[string][]PhaseRow, error) {
	phases := make(map[string][]PhaseRow, len(issues))
	if len(issues) == 0 {
		return phases, nil
	}
	describe := "list the phases of " + issues[0]
	if len(issues) > 1 {
		describe = fmt.Sprintf("list the phases of %d issues from %s", len(issues), issues[0])
	}
	rows, err := tx.Query(ctx, phasesByIssueSQL, issues)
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

func (s *Postgres) PutPhase(ctx context.Context, tx pgx.Tx, phase PhaseRow) error {
	var decision []byte
	if phase.Decision != nil {
		var err error
		if decision, err = json.Marshal(phase.Decision); err != nil {
			return fmt.Errorf("put %s phase on %s: encode the review decision: %w", phase.Role, phase.Issue, err)
		}
	}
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
	tag, err := tx.Exec(ctx, statement,
		phase.Issue, string(phase.Role), string(phase.Claim), phase.HandoffCommit, phase.Pass, phase.HandoffRecord, phase.HandoffVersion, phase.HandoffReport, phase.HandoffSession,
		backwardMoves, phase.Verdict, phase.Summary, decision, phase.CompletedAt,
		entry, entryTask, awaiting, raisedAt, phase.ReviewedHead, phase.StepTask, phase.StepPlace, reviews,
	)
	if err != nil {
		return fmt.Errorf("put %s phase on %s: %w", phase.Role, phase.Issue, err)
	}
	noteRowsWritten(ctx, tag)
	return nil
}

func (s *Postgres) MovePhaseToStep(ctx context.Context, tx pgx.Tx, issue string, role claim.Role, task string, place int) error {
	tag, err := tx.Exec(ctx, `update phases set source = row($3::text, $4::integer)::retained_phase_source
		where issue = $1 and role = $2 and source = row('', 0)::retained_phase_source`,
		issue, string(role), task, place)
	if err != nil {
		return fmt.Errorf("move the %s's row of no step on %s to step %d of task %s: %w", role, issue, place, task, err)
	}
	noteRowsWritten(ctx, tag)
	return nil
}

type phaseFields struct {
	phase PhaseRow

	decision, backwardMoves, awaiting, reviews []byte
}

func scanPhaseFields(row scanner) (phaseFields, error) {
	var fields phaseFields
	phase := &fields.phase
	var role, token string
	var raisedAt *time.Time
	if err := row.Scan(&phase.Issue, &role, &token, &phase.HandoffCommit, &phase.Pass, &phase.HandoffRecord, &phase.HandoffVersion, &phase.HandoffReport, &phase.HandoffSession,
		&fields.backwardMoves, &phase.Verdict, &phase.Summary, &fields.decision, &phase.CompletedAt,
		&phase.Entry, &phase.EntryTask, &fields.awaiting, &raisedAt, &phase.ReviewedHead, &phase.StepTask, &phase.StepPlace, &fields.reviews); err != nil {
		return phaseFields{}, err
	}
	if raisedAt != nil {
		phase.EntryRaisedAt = raisedAt.UTC()
	}
	phase.CompletedAt = phase.CompletedAt.UTC()
	phase.Role, phase.Claim = claim.Role(role), claim.Token(token)
	return fields, nil
}

func (fields phaseFields) decode() (PhaseRow, error) {
	phase := fields.phase
	var err error
	if phase.Decision, err = decodeDecision(fields.decision); err != nil {
		return PhaseRow{}, err
	}
	if fields.awaiting != nil {
		phase.EntryAwaiting = &Awaiting{}
		if err = json.Unmarshal(fields.awaiting, phase.EntryAwaiting); err != nil {
			return PhaseRow{}, fmt.Errorf("decode the wait the entry's resume answers: %w", err)
		}
	}
	if phase.BackwardMoves, err = decodeBackwardMoves(fields.backwardMoves); err != nil {
		return PhaseRow{}, err
	}
	if !bytes.Equal(fields.reviews, []byte("{}")) {
		if err := json.Unmarshal(fields.reviews, &phase.Reviews); err != nil {
			return PhaseRow{}, fmt.Errorf("decode the agents' reviewed heads: %w", err)
		}
		if len(phase.Reviews) == 0 {
			phase.Reviews = nil
		}
	}
	return phase, nil
}

func scanPhase(row scanner) (PhaseRow, error) {
	fields, err := scanPhaseFields(row)
	if err != nil {
		return PhaseRow{}, err
	}
	return fields.decode()
}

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
