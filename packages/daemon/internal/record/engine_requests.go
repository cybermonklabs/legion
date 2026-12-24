package record

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/engineevent"
)

type EngineRequest struct {
	ID, Kind, Issue, State                string
	RunEpoch, ModeEpoch, ExpectedRevision int64
	OutboxID                              int64
	Body                                  []byte
	Answer                                engineevent.EngineHTTPAnswer
}

type EngineRequestPost struct {
	RequestID string `json:"request_id"`
}

func (EngineRequestPost) OutboxKind() OutboxKind { return OutboxKindEngineRequest }

type engineRequestQueue interface {
	EnqueueID(context.Context, pgx.Tx, OutboxRow) (int64, error)
}

func QueueEngineSessionFact(ctx context.Context, tx pgx.Tx, queue engineRequestQueue, attempt SessionAttempt,
	state, cause string, revision int64, at time.Time, waitID string,
) (string, error) {
	identity := attempt.ID + ":" + strconv.FormatUint(attempt.LaunchGeneration, 10) + ":" + state
	if state == SessionFailed || state == SessionEnded {
		identity += ":" + cause
	}
	if waitID != "" {
		identity += ":" + waitID
	}
	id := uuid.NewSHA1(uuid.NameSpaceOID, []byte(identity)).String()
	if _, found, err := ReadEngineRequest(ctx, tx, id); err != nil || found {
		return id, err
	}
	fact := engineevent.EngineSessionFactRequest{
		RequestID: id, RunEpoch: attempt.RunEpoch, ModeEpoch: attempt.ModeEpoch, ExpectedRevision: revision,
		AuthorityEpoch: json.RawMessage("null"), SessionAttempt: attempt.ID, Role: attempt.Role, State: state, Cause: cause,
	}
	if attempt.RequestID != "" {
		fact.RequestIDOfSession = &attempt.RequestID
	}
	if attempt.SessionID != "" {
		fact.SessionID = &attempt.SessionID
	}
	if attempt.AgentKey != "" {
		fact.AgentKey = &attempt.AgentKey
	}
	body, err := json.Marshal(fact)
	if err != nil {
		return "", err
	}
	_, err = QueueEngineRequest(ctx, tx, queue, EngineRequest{
		ID: id, Kind: "session_fact", Issue: attempt.Issue, RunEpoch: attempt.RunEpoch, ModeEpoch: attempt.ModeEpoch,
		ExpectedRevision: revision, Body: body,
	}, at)
	return id, err
}

// QueueEngineRequest makes the caller's state change and its owed request one commit. Dispatch
// digests the request bytes, so the sender uses the saved body, not the current issue revision.
func QueueEngineRequest(ctx context.Context, tx pgx.Tx, queue engineRequestQueue, request EngineRequest, at time.Time) (int64, error) {
	digest := sha256.Sum256(request.Body)
	tag, err := tx.Exec(ctx, `insert into engine_requests
		(request_id, kind, issue_key, run_epoch, mode_epoch, expected_revision, payload, payload_sha256, owed_since)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9) on conflict (request_id) do nothing`,
		request.ID, request.Kind, request.Issue, request.RunEpoch, request.ModeEpoch, request.ExpectedRevision, request.Body, digest[:], at)
	if err != nil {
		return 0, err
	}
	if tag.RowsAffected() == 0 {
		var id int64
		var previous []byte
		err := tx.QueryRow(ctx, `select outbox_id, payload_sha256 from engine_requests
			where request_id = $1 and issue_key = $2 and kind = $3`, request.ID, request.Issue, request.Kind).Scan(&id, &previous)
		if err != nil {
			return 0, fmt.Errorf("read queued engine request %s: %w", request.ID, err)
		}
		if !bytes.Equal(digest[:], previous) {
			return 0, fmt.Errorf("queued engine request %s already has a different body", request.ID)
		}
		return id, nil
	}
	row, err := NewOutboxRow(request.Issue, EngineRequestPost{RequestID: request.ID}, at)
	if err != nil {
		return 0, err
	}
	row.BindRunEpoch(request.RunEpoch)
	id, err := queue.EnqueueID(ctx, tx, row)
	if err != nil {
		return 0, err
	}
	_, err = tx.Exec(ctx, `update engine_requests set outbox_id = $2 where request_id = $1`, request.ID, id)
	return id, err
}

func ReadEngineRequest(ctx context.Context, db interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, id string) (EngineRequest, bool, error) {
	var request EngineRequest
	var answer []byte
	err := db.QueryRow(ctx, `select request_id::text, kind, issue_key, run_epoch, mode_epoch,
		expected_revision, payload, outbox_id, state, answer from engine_requests where request_id = $1`, id).
		Scan(&request.ID, &request.Kind, &request.Issue, &request.RunEpoch, &request.ModeEpoch,
			&request.ExpectedRevision, &request.Body, &request.OutboxID, &request.State, &answer)
	if errors.Is(err, pgx.ErrNoRows) {
		return EngineRequest{}, false, nil
	}
	if err != nil {
		return EngineRequest{}, false, err
	}
	if len(answer) > 0 {
		if err := json.Unmarshal(answer, &request.Answer); err != nil {
			return EngineRequest{}, false, err
		}
	}
	return request, true, nil
}

func SettleEngineRequest(ctx context.Context, tx pgx.Tx, issue string, answer engineevent.EngineHTTPAnswer, at time.Time) (bool, error) {
	switch answer.Answer {
	case "committed", "refused", "cancelled":
	default:
		return false, fmt.Errorf("engine request %s has no terminal answer", answer.RequestID)
	}
	tag, err := tx.Exec(ctx, `update engine_requests set state = $4, answer = $5::jsonb, answered_at = $6
		where request_id = $1 and issue_key = $2 and kind = $3 and state = 'owed'`,
		answer.RequestID, issue, answer.RequestKind, answer.Answer, answer, at)
	return tag.RowsAffected() == 1, err
}
