package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

func FlowHoldsTx(ctx context.Context, tx pgx.Tx, project string) (bool, error) {
	var holds bool
	err := tx.QueryRow(ctx, `select holds from project_flow_holds_changes where project=$1 order by id desc limit 1`, project).Scan(&holds)
	if errors.Is(err, pgx.ErrNoRows) {
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("read the flow holds of %s: %w", project, err)
	}
	return holds, nil
}

func RecordFlowHoldsTx(ctx context.Context, tx pgx.Tx, project string, holds bool, by PauseActor, reason string, at time.Time) error {
	if err := by.validate(); err != nil {
		return fmt.Errorf("change the flow holds of %s: %w", project, err)
	}
	if by.Kind != PauseByOperator {
		return fmt.Errorf("change the flow holds of %s: only the operator switches the flow holds, and %s is no operator", project, by.Kind)
	}
	if strings.TrimSpace(reason) == "" {
		return fmt.Errorf("change the flow holds of %s: a change needs a reason", project)
	}
	if _, err := tx.Exec(ctx, `insert into project_flow_holds_changes(project,holds,by_kind,by_session,reason,changed_at)
		values ($1,$2,$3,$4,$5,$6)`, project, holds, string(by.Kind), by.Session, reason, at); err != nil {
		return fmt.Errorf("change the flow holds of %s: %w", project, err)
	}
	return nil
}
