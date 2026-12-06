package record

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
)

// claimWaitColumns are claim_waits' columns under the alias w, in the order waitScan reads them.
// Every read of a wait names the table as w, the claim read's join (readRoleClaims) among them,
// so the one list serves them all.
const claimWaitColumns = `w.id, w.project, w.claim_token, w.issue, w.role, w.generation, w.phase,
	w.phase_entry, w.taken_entry, w.session, w.waiting_on, w.wake_at, w.declared_at,
	w.ended_at, w.end_cause, w.ended_by`

// DeclareWait ends the claim's wait that has no end, as replaced by wait, and inserts wait, in
// the caller's transaction (Store.DeclareWait). The end comes first because the partial unique
// index claim_waits_standing refuses a second row of one claim with no end.
func (s *Postgres) DeclareWait(ctx context.Context, tx pgx.Tx, wait ClaimWait) (*ClaimWait, error) {
	switch {
	case wait.ID == "" || wait.Project == "" || wait.Token == "":
		return nil, errors.New("declare a wait: the wait's id, project and claim are required")
	case strings.TrimSpace(wait.WaitingOn) == "":
		return nil, fmt.Errorf("declare wait %s of %s: what it waits on is required", wait.ID, wait.Token)
	case wait.WakeAt.IsZero() || wait.DeclaredAt.IsZero():
		return nil, fmt.Errorf("declare wait %s of %s: its time and its declaration time are required", wait.ID, wait.Token)
	case wait.Generation > maxInt64:
		return nil, fmt.Errorf("declare wait %s of %s: generation %d does not fit a bigint", wait.ID, wait.Token, wait.Generation)
	}
	replaced, err := scanClaimWait(tx.QueryRow(ctx, `update claim_waits as w
		set ended_at = $3, end_cause = $4, ended_by = $5
		where w.project = $1 and w.claim_token = $2 and w.ended_at is null
		returning `+claimWaitColumns,
		wait.Project, string(wait.Token), wait.DeclaredAt, WaitReplaced, wait.ID))
	if err != nil {
		return nil, fmt.Errorf("declare wait %s of %s: end the wait it replaces: %w", wait.ID, wait.Token, err)
	}
	if _, err := tx.Exec(ctx, `insert into claim_waits (id, project, claim_token, issue, role, generation, phase,
		phase_entry, taken_entry, session, waiting_on, wake_at, declared_at)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)`,
		wait.ID, wait.Project, string(wait.Token), wait.Issue, string(wait.Role), int64(wait.Generation), string(wait.Phase),
		wait.PhaseEntry, wait.TakenEntry, wait.Session, wait.WaitingOn, wait.WakeAt, wait.DeclaredAt); err != nil {
		return nil, fmt.Errorf("declare wait %s of %s: %w", wait.ID, wait.Token, err)
	}
	return replaced, nil
}

// EndWait ends the wait waitID of the claim token in project, if it has no end yet
// (Store.EndWait). The condition on the id is what makes an end that names a replaced wait
// change nothing, and the condition on ended_at what keeps an ended wait's first end.
func (s *Postgres) EndWait(ctx context.Context, tx pgx.Tx, project string, token claim.Token, waitID, cause, endedBy string, at time.Time) (bool, error) {
	if cause == "" || endedBy == "" || at.IsZero() {
		return false, fmt.Errorf("end wait %s of %s: its cause, the fact that ends it and its time are required", waitID, token)
	}
	tag, err := tx.Exec(ctx, `update claim_waits set ended_at = $4, end_cause = $5, ended_by = $6
		where project = $1 and claim_token = $2 and id = $3 and ended_at is null`,
		project, string(token), waitID, at, cause, endedBy)
	if err != nil {
		return false, fmt.Errorf("end wait %s of %s: %w", waitID, token, err)
	}
	return tag.RowsAffected() == 1, nil
}

// StandingWaits is every wait row of project's claims that has no end, by token
// (Store.StandingWaits). The partial index claim_waits_standing holds exactly these rows.
func (s *Postgres) StandingWaits(ctx context.Context, tx pgx.Tx, project string) ([]ClaimWait, error) {
	rows, err := tx.Query(ctx, `select `+claimWaitColumns+` from claim_waits w
		where w.project = $1 and w.ended_at is null order by w.claim_token`, project)
	if err != nil {
		return nil, fmt.Errorf("read the standing waits of %s: %w", project, err)
	}
	defer rows.Close()
	var waits []ClaimWait
	for rows.Next() {
		var scan waitScan
		if err := rows.Scan(scan.dest()...); err != nil {
			return nil, fmt.Errorf("read the standing waits of %s: %w", project, err)
		}
		waits = append(waits, *scan.wait())
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the standing waits of %s: %w", project, err)
	}
	return waits, nil
}

// staleWaitRecordMoved is the part of the stale-wait candidate filter that reads no plan rows.
// The plan's running steps can change without any of these columns changing, so planned waits
// are candidates too; StaleWaits discards those whose role still takes work.
const staleWaitRecordMoved = `(i.phase <> w.phase or i.generation <> w.generation or i.status = any($2) or r.linger_until is not null
	or coalesce(p.entry, 0) <> w.phase_entry or coalesce(p.completed_at, $3) <> $3 or c.session <> w.session)`

var staleWaitsSQL = `select ` + claimWaitColumns + `,
	i.key, i.tree, i.phase, i.generation, i.status, i.linger_until, r.key, r.tree, r.linger_until,
	p.entry, p.completed_at, c.session, ` + pods.RunningColumn("i.key", "i.generation") + `, ` + staleWaitRecordMoved + `
	from claim_waits w
	join claims c on c.token = w.claim_token and c.project = w.project
	join issues i on i.key = w.issue
	join issues r on r.key = i.tree
	left join lateral (select entry, completed_at from phases where issue = w.issue and role = w.role
		order by ` + phaseRowNowOrder + ` limit 1) p on true
	where w.project = $1 and w.ended_at is null
	and (` + staleWaitRecordMoved + ` or exists (select 1 from issue_plans where issue = i.key and generation = i.generation))
	order by w.claim_token`

// StaleWaits reads each wait with no end beside its issue, tree root, current role's phases row
// (PhaseRowOf's order) and claim, in one statement. Running steps are hydrated by the same
// pods.RunningColumn, DecodeRunning and RunningOf as Issue, so the wait reconciler can judge the
// role against the work it runs now, not a shallow issue copy.
//
// A candidate has changed one of the declaration's recorded terms (staleWaitRecordMoved), or
// holds plan rows: a task can stop, be held, wait for its agent or change roles without changing
// the issue's phase. A planned wait with no other change is discarded while its role still takes
// work (Issue.TakesWork), so unchanged waits remain absent. The design gate is not read here:
// its closing ends held mergers' waits in that fact (workflow's putGateTold).
//
// completed_at is never null: a row with no completion holds the zero time PutPhase writes for
// it, which is the column's default too, so the filter compares it with that zero rather than with
// null. A role with no phases row reads as the zero row, on entry 0 with no completion
// (PhaseRowOf).
func (s *Postgres) StaleWaits(ctx context.Context, tx pgx.Tx, project string) ([]WaitReading, error) {
	rows, err := tx.Query(ctx, staleWaitsSQL, project, OutOfWorkflowStatuses, time.Time{})
	if err != nil {
		return nil, fmt.Errorf("read the stale waits of %s: %w", project, err)
	}
	defer rows.Close()
	var readings []WaitReading
	for rows.Next() {
		var wait waitScan
		var reading WaitReading
		var issuePhase string
		var generation int64
		var entry *int64
		var completed *time.Time
		var running []byte
		var moved bool
		if err := rows.Scan(append(wait.dest(), &reading.Issue.Key, &reading.Issue.Tree, &issuePhase, &generation,
			&reading.Issue.Status, &reading.Issue.LingerUntil, &reading.Root.Key, &reading.Root.Tree, &reading.Root.LingerUntil,
			&entry, &completed, &reading.Claim.Session, &running, &moved)...); err != nil {
			return nil, fmt.Errorf("read the stale waits of %s: %w", project, err)
		}
		reading.Claim.Wait = wait.wait()
		reading.Issue.Phase, reading.Issue.Generation = phase.Phase(issuePhase), uint64(generation)
		runningRows, planned, err := pods.DecodeRunning(running)
		if err != nil {
			return nil, fmt.Errorf("read the running steps of stale wait %s: %w", reading.Claim.Wait.ID, err)
		}
		reading.Issue.Running = RunningOf(reading.Issue, planned, runningRows)
		if !moved && slices.ContainsFunc(reading.Issue.Running, func(step RunningStep) bool {
			return step.Role == reading.Claim.Wait.Role && reading.Issue.TakesWork(step)
		}) {
			continue
		}
		reading.Row = PhaseRow{Issue: reading.Issue.Key, Role: reading.Claim.Wait.Role, Entry: valueOrZero(entry),
			CompletedAt: valueOrZero(completed)}
		readings = append(readings, reading)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the stale waits of %s: %w", project, err)
	}
	return readings, nil
}

// scanClaimWait reads the one row of claimWaitColumns row holds, nil for none.
func scanClaimWait(row pgx.Row) (*ClaimWait, error) {
	var scan waitScan
	if err := row.Scan(scan.dest()...); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	return scan.wait(), nil
}

// waitScan is the destination of claimWaitColumns. Every column is read as nullable, because the
// claim read takes them through a left join (readRoleClaims), which matches no row for a claim
// with no wait; the three end columns are null on every wait with no end.
type waitScan struct {
	id, project, token, issue, role, phase, session, waitingOn, endCause, endedBy *string
	generation, phaseEntry, takenEntry                                            *int64
	wakeAt, declaredAt, endedAt                                                   *time.Time
}

// dest is the scan destinations, in claimWaitColumns' order.
func (w *waitScan) dest() []any {
	return []any{&w.id, &w.project, &w.token, &w.issue, &w.role, &w.generation, &w.phase,
		&w.phaseEntry, &w.takenEntry, &w.session, &w.waitingOn, &w.wakeAt, &w.declaredAt,
		&w.endedAt, &w.endCause, &w.endedBy}
}

// wait is the row scanned, nil where the join matched none.
func (w *waitScan) wait() *ClaimWait {
	if w.id == nil {
		return nil
	}
	return &ClaimWait{
		ID:         *w.id,
		Project:    valueOrZero(w.project),
		Token:      claim.Token(valueOrZero(w.token)),
		Issue:      valueOrZero(w.issue),
		Role:       claim.Role(valueOrZero(w.role)),
		Generation: uint64(valueOrZero(w.generation)),
		Phase:      phase.Phase(valueOrZero(w.phase)),
		PhaseEntry: valueOrZero(w.phaseEntry),
		TakenEntry: valueOrZero(w.takenEntry),
		Session:    valueOrZero(w.session),
		WaitingOn:  valueOrZero(w.waitingOn),
		WakeAt:     valueOrZero(w.wakeAt),
		DeclaredAt: valueOrZero(w.declaredAt),
		EndedAt:    valueOrZero(w.endedAt),
		EndCause:   valueOrZero(w.endCause),
		EndedBy:    valueOrZero(w.endedBy),
	}
}

// valueOrZero is what p points to, the zero value for nil.
func valueOrZero[T any](p *T) T {
	if p == nil {
		var zero T
		return zero
	}
	return *p
}
