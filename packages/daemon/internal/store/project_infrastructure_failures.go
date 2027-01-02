package store

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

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
	issue := c.Issue
	if issue == "" {
		issue = project
	}
	reason := fmt.Sprintf("The latest failure was %s during %s (%s, %s, %s, %s): %s",
		c.Token, f.Stage, f.Boundary, f.Class, f.Code, f.Cause, f.Detail)
	_, err = recordInfrastructureRunOutcome(ctx, tx, project, issue, reason, f.At)
	return err
}

// RecordPodCapacityInfrastructureOutcome counts a capacity wait and returns the issue of any new general notice.
func RecordPodCapacityInfrastructureOutcome(ctx context.Context, tx pgx.Tx, project, issue, reason string, at time.Time) (string, error) {
	return recordInfrastructureRunOutcome(ctx, tx, strings.ToUpper(project), issue, reason, at)
}

func recordInfrastructureRunOutcome(ctx context.Context, tx pgx.Tx, project, issue, reason string, at time.Time) (string, error) {
	var failures int
	var sent bool
	err := tx.QueryRow(ctx, `insert into core_obligation_tables as run (core, project, state)
		values ('worker-infrastructure', $1, jsonb_build_object('failures', 1, 'noticeSent', false,
			'lastIssue', nullif($2::text, ''), 'lastReason', nullif($3::text, '')))
		on conflict (core, project) do update set state = jsonb_build_object(
			'failures', least((run.state->>'failures')::integer + 1, $4),
			'noticeSent', coalesce((run.state->>'noticeSent')::boolean, (run.state->>'failures')::integer >= $4),
			'lastIssue', coalesce(excluded.state->>'lastIssue', run.state->>'lastIssue'),
			'lastReason', coalesce(excluded.state->>'lastReason', run.state->>'lastReason'))
		returning (state->>'failures')::integer, (state->>'noticeSent')::boolean,
			coalesce(state->>'lastIssue', ''), coalesce(state->>'lastReason', '')`,
		project, issue, reason, infrastructureNoticeAt).Scan(&failures, &sent, &issue, &reason)
	if err != nil || sent || failures < infrastructureNoticeAt || issue == "" {
		return "", err
	}
	body, err := json.Marshal(map[string]string{
		"kind":   workerevent.InfrastructureFailureRunNotice,
		"reason": "Six infrastructure failures in a row prevented workers from starting, registering or stopping. " + reason,
	})
	if err != nil {
		return "", err
	}
	if _, err := insertOutboxRow(ctx, tx, project, issue, IdleReleaseRow{Kind: "controller_notice", Payload: body}, at); err != nil {
		return "", err
	}
	_, err = tx.Exec(ctx, `update core_obligation_tables
		set state = jsonb_set(state, '{noticeSent}', 'true'::jsonb)
		where core = 'worker-infrastructure' and project = $1`, project)
	return issue, err
}
