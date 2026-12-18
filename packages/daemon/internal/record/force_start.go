package record

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

// ForceStartDecision links an explicit action to its canonical act and permit
// generation. The request snapshot contains no bearer or token hash.
type ForceStartDecision struct {
	Request   dispatch.ForceStartRequest `json:"request"`
	Result    dispatch.ForceStartResult  `json:"result"`
	Action    string                     `json:"action"`
	DecidedAt time.Time                  `json:"decided_at"`
}

func (s *Postgres) ForceStartDecision(ctx context.Context, tx pgx.Tx, requestID string) (*ForceStartDecision, error) {
	var raw []byte
	err := tx.QueryRow(ctx, `select decision from force_start_decisions where request_id = $1`, requestID).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read force start decision %s: %w", requestID, err)
	}
	var decision ForceStartDecision
	if err := json.Unmarshal(raw, &decision); err != nil {
		return nil, fmt.Errorf("decode force start decision %s: %w", requestID, err)
	}
	return &decision, nil
}

// PutForceStartDecision never replaces a decision, even with the same value.
// Its caller reads replay first under the fact lock. A conflicting insertion
// therefore rolls back the entire start rather than losing its attribution.
func (s *Postgres) PutForceStartDecision(ctx context.Context, tx pgx.Tx, decision ForceStartDecision) error {
	if _, err := uuid.Parse(decision.Request.RequestID); err != nil {
		return fmt.Errorf("force start decision requires a request uuid: %w", err)
	}
	if decision.Action != "force-start" || decision.DecidedAt.IsZero() || decision.Request.RequestID != decision.Result.RequestID || decision.Request.Issue != decision.Result.Issue {
		return errors.New("force start decision requires matching request, issue, action and decision time")
	}
	if err := validateForceStartResult(decision.Result); err != nil {
		return err
	}
	raw, err := json.Marshal(decision)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `insert into force_start_decisions (request_id, project, issue, decision) values ($1, $2, $3, $4)`, decision.Request.RequestID, decision.Request.Project, decision.Request.Issue, raw)
	if err != nil {
		return fmt.Errorf("record force start decision %s: %w", decision.Request.RequestID, err)
	}
	return nil
}

// InitialStartQueued answers whether issue's first start of generation is queued with the entry
// that carries its task: an architect's entry on its phases row, a worker's on the run of its plan
// task's step (step_starts), where the worker's entry lives.
func (s *Postgres) InitialStartQueued(ctx context.Context, tx pgx.Tx, issue string, generation uint64) (bool, error) {
	var started bool
	err := tx.QueryRow(ctx, `select exists (
		select 1 from outbox o
		where o.issue = $1 and o.kind = 'supervise' and o.payload->>'op' = 'start'
			and o.payload->>'generation' = $2 and nullif(o.payload->>'task', '') is not null
			and (o.payload->>'entry')::bigint > 0
			and (exists (select 1 from phases p where p.issue = o.issue and p.role = o.payload->>'role'
					and p.entry = (o.payload->>'entry')::bigint and p.entry_task = o.payload->>'task')
				or exists (select 1 from step_starts r where r.issue = o.issue and r.generation = $2::bigint
					and r.task = o.payload->>'planTask' and r.entry = (o.payload->>'entry')::bigint
					and r.entry_task = o.payload->>'task'))
	)`, issue, fmt.Sprint(generation)).Scan(&started)
	if err != nil {
		return false, fmt.Errorf("read the initial task and entry of %s: %w", issue, err)
	}
	return started, nil
}
