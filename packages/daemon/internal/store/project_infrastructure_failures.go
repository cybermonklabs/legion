package store

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const infrastructureNoticeAt = 6

func recordInfrastructureOutcome(ctx context.Context, tx pgx.Tx, c supervise.Claim, stood storedClaim) error {
	project := strings.ToUpper(c.Project)
	if c.InfrastructureFailure == nil && c.State == supervise.StateReady && stood.state != supervise.StateReady {
		if _, err := tx.Exec(ctx, `update claims set infrastructure_failure = null where token = $1 and infrastructure_failure is not null`, c.Token); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `insert into project_infrastructure_failure_runs (project, failures) values ($1, 0)
			on conflict (project) do update set failures = 0`, project)
		return err
	}
	f := c.InfrastructureFailure
	if f == nil {
		return nil
	}
	written, err := tx.Exec(ctx, `update claims set infrastructure_failure = $2::jsonb
		where token = $1 and infrastructure_failure->>'id' is distinct from $3`, c.Token, f, f.ID)
	if err != nil {
		return err
	}
	if written.RowsAffected() == 0 {
		if f.PendingStop != nil {
			return nil
		}
		_, err = tx.Exec(ctx, `update claims set infrastructure_failure = infrastructure_failure - 'pendingStop'
			where token = $1 and infrastructure_failure->>'id' = $2 and infrastructure_failure ? 'pendingStop'`, c.Token, f.ID)
		return err
	}
	var n int
	err = tx.QueryRow(ctx, `insert into project_infrastructure_failure_runs (project, failures) values ($1, 1)
		on conflict (project) do update set failures = project_infrastructure_failure_runs.failures + 1
		where project_infrastructure_failure_runs.failures < $2 returning failures`, project, infrastructureNoticeAt).Scan(&n)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil || n != infrastructureNoticeAt {
		return err
	}
	row, err := record.NewOutboxRow(project, record.ControllerNotice{Kind: record.InfrastructureFailuresNotice,
		Reason: fmt.Sprintf("Six infrastructure failures in a row prevented workers from starting, registering or stopping. The last was %s during %s (%s, %s, %s, %s): %s",
			c.Token, f.Stage, f.Boundary, f.Class, f.Code, f.Cause, f.Detail)}, f.At)
	if err != nil {
		return err
	}
	return record.NewStore().Enqueue(ctx, tx, row)
}
