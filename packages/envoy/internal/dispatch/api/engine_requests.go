package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workrecord"
)

const (
	refusedNotCustodian       = "not_custodian"
	refusedRunEpochStale      = "run_epoch_stale"
	refusedModeEpochStale     = "mode_epoch_stale"
	refusedModeNotA2          = "mode_not_a2"
	refusedRecordRevisionMove = "record_revision_stale"
	refusedCloseBasisUnmet    = "close_basis_unmet"
)

type engineAnswerRecovery struct {
	Answer engineevent.EngineRequestAnswer `json:"engine_answer"`
}

func (s *server) replayEngineAnswer(w http.ResponseWriter, _ *http.Request, point engineAnswerRecovery, _ []byte) {
	WriteJSON(w, http.StatusOK, point.Answer)
}

type engineRequest struct {
	kind                   string
	runEpoch, modeEpoch    int64
	expectedRecordRevision int64
	actor                  *engineevent.EngineActor
}

func (s *server) engineWriter(r *http.Request, req engineRequest) (issueWriter, error) {
	var supplied *model.Actor
	if req.actor != nil {
		supplied = &model.Actor{Kind: req.actor.Kind, ID: req.actor.ID}
	}
	writer, err := s.requestWriter(r, supplied)
	if err == nil && !credentialProvesSession(writer.actor) {
		err = errorf(apicode.StatusWriteNotPermitted, "an engine request is written by a session, which names itself in actor where its credential proves none")
	}
	return writer, err
}

type engineCommit struct {
	result    any
	refusal   string
	published []model.Event
}

type engineApply func(ctx context.Context, tx pgx.Tx, issue workrecord.Issue, actor model.Actor, requestID string, revision int64) (engineCommit, error)

type afterRefusal func(ctx context.Context, tx pgx.Tx, issue workrecord.Issue) ([]model.Event, error)

func engineRequestID(r *http.Request) (string, error) {
	key := r.Header.Get(contracts.IdempotencyKeyHeader)
	id, err := uuid.Parse(key)
	if err != nil || id == uuid.Nil || id.String() != strings.ToLower(key) {
		return "", errorf(apicode.KeyInvalid, "an engine request names its request id, a UUID, in %s", contracts.IdempotencyKeyHeader)
	}
	return id.String(), nil
}

func (s *server) commitEngineRequest(w http.ResponseWriter, r *http.Request, req engineRequest, apply engineApply, refused afterRefusal) {
	ctx := r.Context()
	requestID, err := engineRequestID(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	writer, err := s.engineWriter(r, req)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	actor := writer.actor
	key := r.PathValue("key")
	tx, err := s.begin(ctx)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	if err := store.LockOwner(ctx, tx, store.IssueOwner(key)); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	issue, err := workrecord.ReadIssue(ctx, tx, key)
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, r, apicode.IssueNotFound, "issue not found")
		return
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	revision, err := workrecord.RecordRevision(ctx, tx, key)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	refusal, err := s.engineFence(ctx, tx, issue, actor, req, revision)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	var committed engineCommit
	if refusal == "" {
		attempt, err := tx.Begin(ctx)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		committed, err = apply(ctx, attempt, issue, actor, requestID, revision)
		if err != nil {
			_ = attempt.Rollback(ctx)
			s.writeHandlerError(w, r, err)
			return
		}
		refusal = committed.refusal
		if refusal == "" {
			err = attempt.Commit(ctx)
		} else {
			committed.published = nil
			err = attempt.Rollback(ctx)
			if err == nil && refused != nil {
				committed.published, err = refused(ctx, tx, issue)
			}
		}
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	answer, err := engineAnswerOf(ctx, tx, key, requestID, req.kind, refusal, committed.result)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := bindRequestKeyRecovery(ctx, tx, engineAnswerRecovery{Answer: answer}); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.publish(ctx, committed.published...)
	loseEngineAnswer(req.kind)
	WriteJSON(w, http.StatusOK, answer)
}

func (s *server) engineFence(ctx context.Context, tx pgx.Tx, issue workrecord.Issue, actor model.Actor, req engineRequest, revision int64) (string, error) {
	switch {
	case req.runEpoch != issue.RunEpoch:
		return refusedRunEpochStale, nil
	case req.modeEpoch != issue.ModeEpoch:
		return refusedModeEpochStale, nil
	}
	held, err := readIssueActorRole(ctx, tx, issue.Key, actor)
	if err != nil {
		return "", err
	}
	switch {
	case held.role != "architect":
		return refusedNotCustodian, nil
	case issue.Mode != workrecord.ModeA2:
		return refusedModeNotA2, nil
	case req.expectedRecordRevision != revision:
		return refusedRecordRevisionMove, nil
	}
	return "", nil
}

func engineAnswerOf(ctx context.Context, tx pgx.Tx, key, requestID, kind, refusal string, result any) (engineevent.EngineRequestAnswer, error) {
	answer := engineevent.EngineRequestAnswer{RequestID: requestID, RequestKind: kind, Answer: "committed", Result: json.RawMessage("null")}
	if refusal != "" {
		answer.Answer, answer.Reason = "refused", &refusal
	} else {
		encoded, err := json.Marshal(result)
		if err != nil {
			return answer, fmt.Errorf("encode the answer of request %s: %w", requestID, err)
		}
		answer.Result = encoded
	}
	err := tx.QueryRow(ctx, `select i.last_seq, coalesce(w.record_revision, 0)
		from issues i left join work_records w on w.issue_key = i.key where i.key = $1`, key).
		Scan(&answer.CurrentRevision, &answer.RecordRevision)
	return answer, err
}

func advanceWorkRecord(ctx context.Context, tx pgx.Tx, key string) (int64, error) {
	var revision int64
	err := tx.QueryRow(ctx, `insert into work_records (issue_key, record_revision) values ($1, 1)
		on conflict (issue_key) do update set record_revision = work_records.record_revision + 1
		returning record_revision`, key).Scan(&revision)
	return revision, err
}
