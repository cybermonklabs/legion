package record

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// StagedPlanVersion stays outside the selected plan until the take-in receipt arrives. A terminal
// row keeps the result, not the candidate; a replay can read it after the fact has been spent.
type StagedPlanVersion struct {
	Issue           string
	Generation      uint64
	ArtifactID      string
	Version         int
	ExpectedVersion int
	Fact            json.RawMessage
	Operation       string
	CreatedAt       time.Time
	State           string
	Code            string
	Message         string
	SettledAt       *time.Time
}

func (s *Postgres) PutStagedPlanVersion(ctx context.Context, tx pgx.Tx, v StagedPlanVersion) (bool, error) {
	tag, err := tx.Exec(ctx, `insert into staged_plan_versions (issue, generation, artifact_id, version, expected_version, fact, operation, created_at)
		values ($1, $2, $3, $4, $5, $6, $7::text::uuid, $8) on conflict (issue, artifact_id, version) do nothing`,
		v.Issue, int64(v.Generation), v.ArtifactID, v.Version, v.ExpectedVersion, v.Fact, v.Operation, v.CreatedAt)
	if err != nil {
		return false, fmt.Errorf("stage plan version %d of %s: %w", v.Version, v.Issue, err)
	}
	noteRowsWritten(ctx, tag)
	return tag.RowsAffected() > 0, nil
}

func (s *Postgres) StagedPlanVersion(ctx context.Context, tx pgx.Tx, operation string) (*StagedPlanVersion, error) {
	return readStagedPlan(ctx, tx, `where operation = $1::text::uuid`, operation)
}

func (s *Postgres) PendingStagedPlanVersion(ctx context.Context, tx pgx.Tx, issue string) (*StagedPlanVersion, error) {
	return readStagedPlan(ctx, tx, `where issue = $1 and state = 'pending'`, issue)
}

func readStagedPlan(ctx context.Context, tx pgx.Tx, where, key string) (*StagedPlanVersion, error) {
	var v StagedPlanVersion
	err := tx.QueryRow(ctx, `select issue, generation, artifact_id, version, expected_version, fact, operation::text, created_at,
		state, code, message, settled_at from staged_plan_versions `+where, key).Scan(&v.Issue, &v.Generation, &v.ArtifactID,
		&v.Version, &v.ExpectedVersion, &v.Fact, &v.Operation, &v.CreatedAt, &v.State, &v.Code, &v.Message, &v.SettledAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read staged plan for %s: %w", key, err)
	}
	return &v, nil
}

func (s *Postgres) SettleStagedPlanVersion(ctx context.Context, tx pgx.Tx, operation, state, code, message string) error {
	if state != "taken" && state != "refused" {
		return fmt.Errorf("settle staged plan for operation %s: unknown result %q", operation, state)
	}
	tag, err := tx.Exec(ctx, `update staged_plan_versions set state = $2, code = $3, message = $4, settled_at = now(), fact = null
		where operation = $1::text::uuid and state = 'pending'`, operation, state, code, message)
	if err != nil {
		return fmt.Errorf("settle staged plan for operation %s: %w", operation, err)
	}
	noteRowsWritten(ctx, tag)
	return nil
}

func (s *Postgres) CarryStagedPlanVersion(ctx context.Context, tx pgx.Tx, issue string, from, to uint64) error {
	tag, err := tx.Exec(ctx, `update staged_plan_versions set generation = $3 where issue = $1 and generation = $2 and state = 'pending'`,
		issue, int64(from), int64(to))
	if err != nil {
		return fmt.Errorf("carry staged plan of %s from generation %d to %d: %w", issue, from, to, err)
	}
	noteRowsWritten(ctx, tag)
	return nil
}
