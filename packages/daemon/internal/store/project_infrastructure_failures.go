package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workerevent"
)

const infrastructureNoticeAt = 6

func recordInfrastructureOutcome(ctx context.Context, tx pgx.Tx, c supervise.Claim, stood storedClaim, over bool) error {
	f := c.InfrastructureFailure
	if over && (f == nil || f.Stage != fault.StopWorker) {
		return nil
	}
	project := strings.ToUpper(c.Project)
	if c.InfrastructureFailure == nil && c.State == supervise.StateReady && stood.state != supervise.StateReady {
		if _, err := tx.Exec(ctx, `update claims set infrastructure_failure = null where token = $1 and infrastructure_failure is not null`, c.Token); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `insert into core_obligation_tables (core, project, state)
			values ('worker-infrastructure', $1, '{"failures":0}'::jsonb)
			on conflict (core, project) do update set state = excluded.state`, project)
		return err
	}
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
	if over {
		return nil
	}
	var n int
	err = tx.QueryRow(ctx, `insert into core_obligation_tables as run (core, project, state)
		values ('worker-infrastructure', $1, '{"failures":1}'::jsonb)
		on conflict (core, project) do update set state = jsonb_build_object('failures', (run.state->>'failures')::integer + 1)
		where (run.state->>'failures')::integer < $2 returning (run.state->>'failures')::integer`, project, infrastructureNoticeAt).Scan(&n)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil || n != infrastructureNoticeAt {
		return err
	}
	issue := c.Issue
	if issue == "" {
		issue = project
	}
	body, err := json.Marshal(map[string]string{
		"kind": workerevent.InfrastructureFailureRunNotice,
		"reason": fmt.Sprintf("Six infrastructure failures in a row prevented workers from starting, registering or stopping. The last was %s during %s (%s, %s, %s, %s): %s",
			c.Token, f.Stage, f.Boundary, f.Class, f.Code, f.Cause, f.Detail),
	})
	if err != nil {
		return err
	}
	_, err = insertOutboxRow(ctx, tx, project, issue, IdleReleaseRow{Kind: "controller_notice", Payload: body}, f.At)
	return err
}
