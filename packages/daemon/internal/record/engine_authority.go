package record

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/engineevent"
)

func ArchitectAuthorityRequestID(attemptID string) string {
	return uuid.NewSHA1(uuid.NameSpaceOID, []byte(attemptID+":architect_authority")).String()
}

func QueueArchitectAuthority(ctx context.Context, tx pgx.Tx, queue engineRequestQueue, attempt SessionAttempt, revision int64, at time.Time) (int64, error) {
	// Lock the issue first, as a stop does. Each attempt is assigned its own number once.
	var seen int64
	if err := tx.QueryRow(ctx, `select architect_authority_epoch from engine_issues
		where issue_key = $1 and run_epoch = $2 and mode_epoch = $3 and mode = 'a2'
		and status not in ('backlog','triage','icebox','done') for update`, attempt.Issue, attempt.RunEpoch, attempt.ModeEpoch).Scan(&seen); err != nil {
		return 0, err
	}
	var epoch int64
	if err := tx.QueryRow(ctx, `update session_attempts a
		set authority_epoch = greatest($2, coalesce((select max(authority_epoch) from session_attempts where issue_key = a.issue_key),0)) + 1
		where attempt_id = $1 and role = 'architect' and state = 'starting' and authority_epoch = 0
		returning authority_epoch`, attempt.ID, seen).Scan(&epoch); err != nil {
		return 0, fmt.Errorf("reserve architect authority for attempt %s: %w", attempt.ID, err)
	}
	id := ArchitectAuthorityRequestID(attempt.ID)
	wire, err := json.Marshal(engineevent.EngineArchitectAuthorityRequest{RequestID: id,
		RunEpoch: attempt.RunEpoch, ModeEpoch: attempt.ModeEpoch, ExpectedRevision: revision,
		AuthorityEpoch: epoch, SessionAttempt: attempt.ID})
	if err != nil {
		return 0, err
	}
	_, err = QueueEngineRequest(ctx, tx, queue, EngineRequest{ID: id, Issue: attempt.Issue, Kind: "architect_authority",
		RunEpoch: attempt.RunEpoch, ModeEpoch: attempt.ModeEpoch, ExpectedRevision: revision, Body: wire}, at)
	return epoch, err
}

func ProjectArchitectAuthority(ctx context.Context, tx pgx.Tx, issue string, epoch, runEpoch int64) error {
	_, err := tx.Exec(ctx, `update engine_issues set architect_authority_epoch = greatest(architect_authority_epoch, $2)
		where issue_key = $1 and ($3 = 0 or run_epoch = $3)`, issue, epoch, runEpoch)
	return err
}
