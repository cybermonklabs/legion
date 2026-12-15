package record

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// OwnerRunID identifies one attempt. Parsing an ID does not authorize its caller.
type OwnerRunID struct {
	task TaskID
	attempt int64
	claim claim.Token
	nonce uuid.UUID
}

type ownerRunIDWire struct {
	Issue string `json:"i"`
	Generation uint64 `json:"g"`
	Task string `json:"t"`
	Attempt int64 `json:"a"`
	Claim claim.Token `json:"c"`
	Nonce string `json:"n"`
}

func (id OwnerRunID) Task() TaskID { return id.task }
func (id OwnerRunID) Attempt() int64 { return id.attempt }
func (id OwnerRunID) String() string {
	if id.task.zero() || id.attempt <= 0 || id.claim == "" || id.nonce == uuid.Nil {
		return ""
	}
	data, _ := json.Marshal(ownerRunIDWire{id.task.issue, id.task.generation, id.task.id, id.attempt, id.claim, id.nonce.String()})
	return base64.RawURLEncoding.EncodeToString(data)
}

// ParseOwnerRunID checks the canonical form only; storage must fence the parsed ID and caller.
func ParseOwnerRunID(value string) (OwnerRunID, error) {
	data, err := base64.RawURLEncoding.DecodeString(value)
	if err != nil {
		return OwnerRunID{}, fmt.Errorf("invalid owner run ID: %w", err)
	}
	var wire ownerRunIDWire
	if err := json.Unmarshal(data, &wire); err != nil {
		return OwnerRunID{}, fmt.Errorf("invalid owner run ID: %w", err)
	}
	nonce, err := uuid.Parse(wire.Nonce)
	if err != nil {
		return OwnerRunID{}, fmt.Errorf("invalid owner run ID: %w", err)
	}
	id := OwnerRunID{task: TaskID{issue: wire.Issue, generation: wire.Generation, id: wire.Task}, attempt: wire.Attempt, claim: wire.Claim, nonce: nonce}
	if id.String() == "" || id.String() != value {
		return OwnerRunID{}, errors.New("invalid owner run ID")
	}
	return id, nil
}

// OwnerReport is the exact completion submitted by the authenticated owner.
type OwnerReport struct {
	Head string
	JoinAttempt int64
	Verdict string
	Summary string
}

type OwnerReportResult string

const (
	OwnerReportRefused OwnerReportResult = "refused"
	OwnerReportApplied OwnerReportResult = "applied"
	OwnerReportReplayed OwnerReportResult = "replayed"
)

// OwnerRun is one sub-owner attempt, separate from the steps in the plan.
type OwnerRun struct {
	ID OwnerRunID
	Claim claim.Token
	Role claim.Role
	StartedAt time.Time
	EndedAt *time.Time
	JoinedHead string
	Reported bool
	Report OwnerReport
}

const ownerRunColumns = `id::text, issue, generation, task, attempt, claim, role, started_at, ended_at, joined_head, reported,
	report_join_attempt, report_verdict, report_summary`

func scanOwnerRun(row pgx.Row) (OwnerRun, error) {
	var run OwnerRun
	var nonce, issue, task string
	var generation int64
	if err := row.Scan(&nonce, &issue, &generation, &task, &run.ID.attempt, &run.Claim, &run.Role, &run.StartedAt, &run.EndedAt, &run.JoinedHead, &run.Reported,
		&run.Report.JoinAttempt, &run.Report.Verdict, &run.Report.Summary); err != nil {
		return OwnerRun{}, err
	}
	id, err := uuid.Parse(nonce)
	if err != nil {
		return OwnerRun{}, err
	}
	run.ID.task = TaskID{issue: issue, generation: uint64(generation), id: task}
	run.ID.claim, run.ID.nonce = run.Claim, id
	if run.Reported {
		run.Report.Head = run.JoinedHead
	}
	return run, nil
}

// StartOwnerRun serializes attempts on the task and refuses a second open task or claim.
func (s *Postgres) StartOwnerRun(ctx context.Context, tx pgx.Tx, task TaskID, token claim.Token, role claim.Role, at time.Time) (OwnerRun, error) {
	if task.zero() || token == "" || role == "" || at.IsZero() {
		return OwnerRun{}, errors.New("start owner run: task, claim, role and start time are required")
	}
	var storedRole string
	err := tx.QueryRow(ctx, `select owner_role from plan_tasks where issue = $1 and generation = $2 and task = $3
		and not exists (select 1 from issues where key = $1 and generation <> $2) for update`,
		task.issue, int64(task.generation), task.id).Scan(&storedRole)
	if err != nil {
		return OwnerRun{}, fmt.Errorf("lock owner task %s of %s: %w", task.id, task.issue, err)
	}
	if storedRole != string(role) {
		return OwnerRun{}, fmt.Errorf("task %s of %s names owner %q, not %q", task.id, task.issue, storedRole, role)
	}
	id := uuid.New()
	run, err := scanOwnerRun(tx.QueryRow(ctx, `insert into plan_owner_runs (id, issue, generation, task, attempt, claim, role, started_at)
		select $4, $1, $2, $3, coalesce(max(attempt), 0) + 1, $5, $6, $7 from plan_owner_runs
		where issue = $1 and generation = $2 and task = $3 returning `+ownerRunColumns,
		task.issue, int64(task.generation), task.id, id.String(), string(token), string(role), at))
	if err != nil {
		return OwnerRun{}, fmt.Errorf("start owner run of %s/%s: %w", task.issue, task.id, err)
	}
	noteRecordWrite(ctx)
	return run, nil
}

func readOwnerRun(row pgx.Row) (OwnerRun, bool, error) {
	run, err := scanOwnerRun(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return OwnerRun{}, false, nil
	}
	if err != nil {
		return OwnerRun{}, false, err
	}
	return run, true, nil
}

// OwnerRunOfClaim returns a claim's open attempt at one issue generation.
func (s *Postgres) OwnerRunOfClaim(ctx context.Context, tx pgx.Tx, issue string, generation uint64, token claim.Token) (OwnerRun, bool, error) {
	return readOwnerRun(tx.QueryRow(ctx, `select `+ownerRunColumns+` from plan_owner_runs
		where issue = $1 and generation = $2 and claim = $3 and ended_at is null for update`, issue, int64(generation), string(token)))
}

// OwnerRunOfTask returns the open attempt of the task.
func (s *Postgres) OwnerRunOfTask(ctx context.Context, tx pgx.Tx, task TaskID) (OwnerRun, bool, error) {
	return readOwnerRun(tx.QueryRow(ctx, `select `+ownerRunColumns+` from plan_owner_runs
		where issue = $1 and generation = $2 and task = $3 and ended_at is null`, task.issue, int64(task.generation), task.id))
}

// LatestOwnerRunOfTask also returns a stopped or completed attempt.
func (s *Postgres) LatestOwnerRunOfTask(ctx context.Context, tx pgx.Tx, task TaskID) (OwnerRun, bool, error) {
	return readOwnerRun(tx.QueryRow(ctx, `select `+ownerRunColumns+` from plan_owner_runs
		where issue = $1 and generation = $2 and task = $3 order by attempt desc limit 1`, task.issue, int64(task.generation), task.id))
}

// OwnerRunsOf reads the latest owner attempt of each selected task at each issue's generation.
func (s *Postgres) OwnerRunsOf(ctx context.Context, tx pgx.Tx, issues []string) (map[string][]OwnerRun, error) {
	result := make(map[string][]OwnerRun, len(issues))
	if len(issues) == 0 {
		return result, nil
	}
	rows, err := tx.Query(ctx, `with latest as (
		select distinct on (r.issue, r.task) r.* from plan_owner_runs r
		join issues i on i.key = r.issue and i.generation = r.generation
		join plan_tasks t on t.issue = r.issue and t.generation = r.generation and t.task = r.task
		where r.issue = any($1) and t.owner_role <> '' order by r.issue, r.task, r.attempt desc
	) select `+ownerRunColumns+` from latest order by issue, task`, issues)
	if err != nil {
		return nil, fmt.Errorf("read current owner runs: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		run, err := scanOwnerRun(rows)
		if err != nil {
			return nil, fmt.Errorf("read current owner run: %w", err)
		}
		result[run.ID.Task().Issue()] = append(result[run.ID.Task().Issue()], run)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read current owner runs: %w", err)
	}
	return result, nil
}

// FinishOwnerRun records one authenticated report or recognizes an identical earlier receipt.
func (s *Postgres) FinishOwnerRun(ctx context.Context, tx pgx.Tx, id OwnerRunID, caller claim.Token, report OwnerReport, cfg OwnerJoinConfig) (OwnerReportResult, error) {
	if id.String() == "" || caller == "" || caller != id.claim || report.Head == "" ||
		report.JoinAttempt <= 0 || report.Verdict != "pass" {
		return OwnerReportRefused, nil
	}
	run, found, err := readOwnerRun(tx.QueryRow(ctx, `select `+ownerRunColumns+` from plan_owner_runs
		where id = $1 and issue = $2 and generation = $3 and task = $4 and attempt = $5 and claim = $6 for update`,
		id.nonce.String(), id.task.issue, int64(id.task.generation), id.task.id, id.attempt, string(caller)))
	if err != nil || !found {
		return OwnerReportRefused, err
	}
	if run.EndedAt != nil {
		if run.Reported && run.Report == report {
			return OwnerReportReplayed, nil
		}
		return OwnerReportRefused, nil
	}
	_, sources, parts, ready, err := s.ownerJoinInputs(ctx, tx, id, caller)
	if err != nil || !ready {
		return OwnerReportRefused, err
	}
	basis, err := s.currentOwnerBasis(ctx, tx, id, cfg)
	if err != nil {
		return OwnerReportRefused, err
	}
	join, found, err := s.OwnerJoinOfRun(ctx, tx, id)
	if err != nil || !found {
		return OwnerReportRefused, err
	}
	if !join.Done || join.Attempt != report.JoinAttempt || len(join.Conflicts) != 0 || join.Head != report.Head ||
		!reflect.DeepEqual(join.Basis, basis) || !maps.Equal(join.SourceHeads, sources) || !maps.Equal(join.PartHeads, parts) {
		return OwnerReportRefused, nil
	}
	tag, err := tx.Exec(ctx, `update plan_owner_runs set ended_at = now(), reported = true,
		report_join_attempt = $7, report_verdict = $8, report_summary = $9
		where id = $1 and issue = $2 and generation = $3 and task = $4 and attempt = $5
		and claim = $6 and ended_at is null and join_attempt = $7 and join_done and joined_head = $10
		and not exists (select 1 from issues where key = $2 and generation <> $3)`,
		id.nonce.String(), id.task.issue, int64(id.task.generation), id.task.id, id.attempt, string(caller),
		report.JoinAttempt, report.Verdict, report.Summary, report.Head)
	if err != nil {
		return OwnerReportRefused, fmt.Errorf("finish owner run: %w", err)
	}
	noteRowsWritten(ctx, tag)
	if tag.RowsAffected() == 1 {
		return OwnerReportApplied, nil
	}
	return OwnerReportRefused, nil
}

// StopOwnerRun ends the named attempt without recording an owner report.
func (s *Postgres) StopOwnerRun(ctx context.Context, tx pgx.Tx, id OwnerRunID) (bool, error) {
	if id.String() == "" {
		return false, nil
	}
	tag, err := tx.Exec(ctx, `update plan_owner_runs set ended_at = now()
		where id = $1 and issue = $2 and generation = $3 and task = $4 and attempt = $5 and claim = $6 and ended_at is null`,
		id.nonce.String(), id.task.issue, int64(id.task.generation), id.task.id, id.attempt, string(id.claim))
	if err != nil {
		return false, fmt.Errorf("stop owner run: %w", err)
	}
	noteRowsWritten(ctx, tag)
	return tag.RowsAffected() == 1, nil
}
