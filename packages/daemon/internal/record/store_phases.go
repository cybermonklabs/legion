package record

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// phaseColumns is the columns of a phases row as scanPhase reads them, in its order.
const phaseColumns = `issue, role, claim, handoff_commit, pass, handoff_record, handoff_version, rounds, conflict_rounds, backward_moves, cap_told, verdict, summary, last_handoff, decision, completed_at, entry, entry_task, entry_awaiting, entry_raised_at, entry_moved_back, coalesce(entry_from, ''), entry_given_task, entry_given_entry, entry_given_generation, reviewed_head, step_task, step_place`

// phaseRowNowOrder is the order that puts first a role's row now among its phases rows, as
// PhaseRowOf picks it (rowAbove): the highest entry, then the later step, by task and then place.
// The statements that pick that row among many issues' rows order each issue's rows of a role by
// it, and so does the fold of a new generation (clearGeneration), which keeps that row of each
// role. The task is compared in the "C" collation, which is Go's byte order, the order rowAbove
// compares two tasks in: the database's own collation (en_US.utf8 in CI) passes over a hyphen at
// its first level, so it would put `a-c` above `ab` where Go puts it below, and the statements and
// PhaseRowOf would pick different rows.
const phaseRowNowOrder = `entry desc, step_task collate "C" desc, step_place desc`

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
// with the step the row runs, its task and its place, which with the entry pick a role's row now
// among its rows (PhaseRowOf), and with the claim name the worker on the role's step (WorkerClaim).
const listedPhaseColumns = `issue, role, claim, handoff_commit, pass, handoff_record, handoff_version, rounds, backward_moves, decision, entry, step_task, step_place`

// AllPhases is the phases rows of project's issues, by issue, in one statement. Each issue's rows
// are the rows Phases answers for that issue, in the same order (by role, task and place), with
// the columns the state route reads (listedPhaseColumns): the issue, the role, the claim, the
// handoff commit, the pass, the handoff record and its version, the rounds, the counts of the
// moves back, the review decision, the entry and the step the row runs, its task and its place,
// which with the claim name the worker on the role's step (WorkerClaim), whose given entry and
// handshake an issue's view shows. Every other field of a row is zero. An issue with no row has no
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

// PhaseEntries reads the entry of each role's phases row now of issues, the moment it was raised,
// whether a resume raised it (entry_awaiting holds a wait), and the claim and step the row names,
// in one statement, keyed by issue and role: the row PhaseRowOf picks from the issue's rows
// (phaseRowNowOrder), so the two readings take one row. The rows of an issue the record holds none
// of are simply absent, which every reader takes as the zero entry. entry_raised_at is null on a
// row no entry has been raised on (PutPhase), and reads back as the zero moment.
func (s *Postgres) PhaseEntries(ctx context.Context, tx pgx.Tx, issues []string) (map[PhaseRole]PhaseEntry, error) {
	entries := make(map[PhaseRole]PhaseEntry, len(issues))
	if len(issues) == 0 {
		return entries, nil
	}
	rows, err := tx.Query(ctx, `select distinct on (issue, role) issue, role, entry, entry_raised_at, entry_awaiting is not null, claim, step_task from phases
		where issue = any($1) order by issue, role, `+phaseRowNowOrder, issues)
	if err != nil {
		return nil, fmt.Errorf("list the phase entries of %d issues: %w", len(issues), err)
	}
	defer rows.Close()
	for rows.Next() {
		var key PhaseRole
		var role, token string
		var entry PhaseEntry
		var raisedAt *time.Time
		if err := rows.Scan(&key.Issue, &role, &entry.Entry, &raisedAt, &entry.Resumed, &token, &entry.StepTask); err != nil {
			return nil, fmt.Errorf("read a phase entry: %w", err)
		}
		if raisedAt != nil {
			entry.RaisedAt = raisedAt.UTC()
		}
		key.Role, entry.Claim = claim.Role(role), claim.Token(token)
		entries[key] = entry
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list the phase entries of %d issues: %w", len(issues), err)
	}
	return entries, nil
}

// PhasesOf is every phases row of each of issues, by issue, in one statement whatever the number
// of issues: each issue's rows are the rows Phases answers for it, in the same order (by role, task
// and place), every column among them, for a caller that must read the rows of many issues and may
// make no read for each (admit's phaseWorkers and readSlotHolders). An issue with no row has no
// entry, which reads as the empty list Phases answers for it, and no issues reads nothing: the
// query is not made. An error names how many issues the read was of and the first of them.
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
func (s *Postgres) PutPhase(ctx context.Context, tx pgx.Tx, phase PhaseRow) error {
	if phase.Given.Generation > maxInt64 {
		return fmt.Errorf("put %s phase on %s: the generation %d of its given task does not fit a bigint", phase.Role, phase.Issue, phase.Given.Generation)
	}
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
	// entry_raised_at and entry_from are null on a row no entry has been raised on: such a row has
	// no moment to record, and the zero time would read as one; an entry no move raised has no
	// phase it moved from. entry_awaiting is null on every entry no resume raised.
	var raisedAt, from any
	if !phase.EntryRaisedAt.IsZero() {
		raisedAt = phase.EntryRaisedAt
	}
	if phase.EntryFrom != "" {
		from = string(phase.EntryFrom)
	}
	var awaiting []byte
	if phase.EntryAwaiting != nil {
		var err error
		if awaiting, err = json.Marshal(phase.EntryAwaiting); err != nil {
			return fmt.Errorf("put %s phase on %s: encode the wait the entry's resume answers: %w", phase.Role, phase.Issue, err)
		}
	}
	tag, err := tx.Exec(ctx, `insert into phases (issue, role, claim, handoff_commit, pass, handoff_record, handoff_version, rounds, conflict_rounds, backward_moves, cap_told, verdict, summary, last_handoff,
		decision, completed_at, entry, entry_task, entry_awaiting, entry_raised_at, entry_moved_back, entry_from, entry_given_task, entry_given_entry, entry_given_generation, reviewed_head, step_task, step_place)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22, $23, $24, $25, $26, $27, $28)
		on conflict (issue, role, step_task, step_place) do update set claim = excluded.claim,
		handoff_commit = excluded.handoff_commit, pass = excluded.pass,
		handoff_record = excluded.handoff_record, handoff_version = excluded.handoff_version,
		rounds = excluded.rounds, conflict_rounds = excluded.conflict_rounds, backward_moves = excluded.backward_moves,
		cap_told = excluded.cap_told, verdict = excluded.verdict,
		summary = excluded.summary, last_handoff = excluded.last_handoff, decision = excluded.decision,
		completed_at = excluded.completed_at,
		entry = excluded.entry, entry_task = excluded.entry_task, entry_awaiting = excluded.entry_awaiting,
		entry_raised_at = excluded.entry_raised_at, entry_moved_back = excluded.entry_moved_back, entry_from = excluded.entry_from,
		entry_given_task = excluded.entry_given_task, entry_given_entry = excluded.entry_given_entry, entry_given_generation = excluded.entry_given_generation,
		reviewed_head = excluded.reviewed_head`,
		phase.Issue, string(phase.Role), string(phase.Claim), phase.HandoffCommit, phase.Pass, phase.HandoffRecord, phase.HandoffVersion, phase.Rounds, phase.ConflictRounds,
		backwardMoves, phase.CapTold, phase.Verdict, phase.Summary, phase.LastHandoff, decision, phase.CompletedAt,
		phase.Entry, phase.EntryTask, awaiting, raisedAt, phase.EntryMovedBack, from, phase.Given.Task, phase.Given.Entry, int64(phase.Given.Generation),
		phase.ReviewedHead, phase.StepTask, phase.StepPlace,
	)
	if err != nil {
		return fmt.Errorf("put %s phase on %s: %w", phase.Role, phase.Issue, err)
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
	var decision, backwardMoves, awaiting []byte
	var raisedAt *time.Time
	var givenGeneration int64
	if err := row.Scan(&phase.Issue, &role, &token, &phase.HandoffCommit, &phase.Pass, &phase.HandoffRecord, &phase.HandoffVersion, &phase.Rounds, &phase.ConflictRounds,
		&backwardMoves, &phase.CapTold, &phase.Verdict, &phase.Summary, &phase.LastHandoff, &decision, &phase.CompletedAt,
		&phase.Entry, &phase.EntryTask, &awaiting, &raisedAt, &phase.EntryMovedBack, &phase.EntryFrom, &phase.Given.Task, &phase.Given.Entry,
		&givenGeneration, &phase.ReviewedHead, &phase.StepTask, &phase.StepPlace); err != nil {
		return PhaseRow{}, err
	}
	phase.Given.Generation = uint64(givenGeneration)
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
	phase.Role, phase.Claim = claim.Role(role), claim.Token(token)
	return phase, nil
}

// scanListedPhase is scanPhase for a row read with listedPhaseColumns (AllPhases): the same scan of
// each column it reads, and the zero value in every field of a column it does not read.
func scanListedPhase(row scanner) (PhaseRow, error) {
	var phase PhaseRow
	var role, token string
	var decision, backwardMoves []byte
	if err := row.Scan(&phase.Issue, &role, &token, &phase.HandoffCommit, &phase.Pass, &phase.HandoffRecord, &phase.HandoffVersion, &phase.Rounds,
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
