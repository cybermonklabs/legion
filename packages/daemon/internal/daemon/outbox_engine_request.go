package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/engineevent"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/enginefault"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

type engineRequestWriter interface {
	PostQueuedEngineRequest(context.Context, string, string, string, json.RawMessage) (engineevent.EngineHTTPAnswer, error)
}

func (r *outbox) engineRequest(ctx context.Context, row record.OutboxRow, post record.EngineRequestPost) error {
	if r.engineProjectionReady != nil && !r.engineProjectionReady() {
		return errEngineProjectionUnavailable
	}
	request, found, err := record.ReadEngineRequest(ctx, r.pool, post.RequestID)
	if err != nil {
		return err
	}
	if !found || request.Issue != row.Issue || request.OutboxID != row.ID {
		return fmt.Errorf("outbox row %d does not own engine request %s", row.ID, post.RequestID)
	}
	if request.State != "owed" {
		return nil
	}
	writer, ok := r.dispatch.(engineRequestWriter)
	if !ok {
		return fmt.Errorf("cannot send engine request %s without the Dispatch engine writer", request.ID)
	}
	answer, err := writer.PostQueuedEngineRequest(ctx, request.Issue, request.Kind, request.ID, request.Body)
	if err != nil {
		return err
	}
	if answer.Answer == "committed" {
		enginefault.Crash(enginefault.AfterRequestCommit)
	}
	if enginefault.HoldAnswer(request.Kind) {
		return fmt.Errorf("engine fault withheld the Dispatch answer to %s", request.ID)
	}
	settleCtx, cancel := settleContext(ctx)
	defer cancel()
	at := r.now().UTC()
	if err := store.Transact(settleCtx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return r.applyEngineAnswer(ctx, tx, request.Issue, answer, at)
	}); err != nil {
		return err
	}
	if answer.Answer == "refused" {
		r.wake(request.Issue, record.OutboxKindRoleMessage)
	}
	return nil
}

func (r *outbox) applyEngineAnswer(ctx context.Context, tx pgx.Tx, issue string, answer engineevent.EngineHTTPAnswer, at time.Time) error {
	changed, err := record.SettleEngineRequest(ctx, tx, issue, answer, at)
	if err != nil || !changed {
		return err
	}
	if answer.Answer == "committed" && answer.RequestKind == "architect_authority" {
		var granted engineevent.EngineRequestArchitectAuthorityResult
		if err := json.Unmarshal(answer.Result, &granted); err == nil && granted.AuthorityEpoch > 0 {
			return record.ProjectArchitectAuthority(ctx, tx, issue, granted.AuthorityEpoch, 0)
		}
	}
	if answer.Answer != "refused" {
		return nil
	}
	request, found, err := record.ReadEngineRequest(ctx, tx, answer.RequestID)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("settled engine request %s is missing", answer.RequestID)
	}
	var reason string
	if answer.Reason != nil {
		reason = *answer.Reason
	}
	body := fmt.Sprintf("Dispatch refused the daemon's %s request %s at issue revision %d (%s). Read the current work record before deciding what to do next.",
		answer.RequestKind, answer.RequestID, answer.CurrentRevision, reason)
	architect, err := claim.NewToken(r.project, issue, claim.RoleArchitect)
	if err != nil {
		return err
	}
	row, err := record.NewOutboxRow(issue, record.RoleMessage{Role: string(architect), Body: body}, at)
	if err != nil {
		return err
	}
	row.BindRunEpoch(request.RunEpoch)
	return r.records.Enqueue(ctx, tx, row)
}
