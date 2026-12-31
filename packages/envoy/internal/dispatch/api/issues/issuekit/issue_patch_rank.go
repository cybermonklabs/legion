package issuekit

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/boardrank"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/connwait"
)

const rankMoveAttempts = 3

const CloseCheckAttempts = 3

const closeLockRetryWindow = 2 * time.Second

const closeLockRetryDelay = 100 * time.Millisecond

var (
	errCloseLocksContended   = errors.New("close locks contended after sampling an exact branch")
	errCloseConnectionWaited = errors.New("the transaction of a close waited for its connection after sampling an exact branch")
	errCloseWindowEnded      = errors.New("the time to repeat a close ended during its reads")
)

func (s *Server) WriteIssue(ctx context.Context, call core.IssueWriteCall) (IssueWriteResult, error) {
	ctx, ended := core.MarkDependencyWrites(ctx)
	defer ended()
	call.FirstRead = &core.FirstIssueRead{}
	retry := &core.CloseLockRetry{}
	if call.Close != nil {
		call.CloseRetry = retry
	}
	defer func() {
		if retry.Stop != nil {
			retry.Stop()
		}
	}()
	waited, contended := false, false
	for changed := 0; changed < CloseCheckAttempts && ctx.Err() == nil && (retry.Ctx == nil || retry.Ctx.Err() == nil); {
		written, err := s.writeIssueWithRank(ctx, call)
		switch {
		case errors.Is(err, errCloseConnectionWaited):
			waited = true
			_ = s.Clock().Sleep(retry.Ctx, closeLockRetryDelay)
		case errors.Is(err, errCloseLocksContended):
			contended = true
			_ = s.Clock().Sleep(retry.Ctx, closeLockRetryDelay)
		case errors.Is(err, errCloseWindowEnded):
		case errors.Is(err, core.ErrStaleCloseChecks):
			contended = true
			changed++
		default:
			return written, s.RefuseWriteConflict(ctx, err)
		}
		call.CloseRead = nil
	}
	if err := ctx.Err(); err != nil {
		return IssueWriteResult{}, err
	}
	if waited && !contended {
		return IssueWriteResult{}, fmt.Errorf("open the transaction of the close of %s: %w", call.Key, apirefusal.ErrDatabaseSlow)
	}
	return IssueWriteResult{}, CloseCheckInputsChanged(call.Key)
}

func (s *Server) writeIssueWithRank(ctx context.Context, call core.IssueWriteCall) (IssueWriteResult, error) {
	move := call.Fields.Rank
	if move == nil {
		return s.writeIssueAttemptOrDeadlockRetry(ctx, call)
	}
	TrimRankNeighbours(move)
	if move.After != nil || move.Before != nil {
		viewer, err := s.ViewerAt(ctx, call.Writer.Caller)
		if err != nil {
			return IssueWriteResult{}, err
		}
		call.RankVisibility = access.VisibilityArgument(viewer)
	}
	pool, err := s.ReadyPool()
	if err != nil {
		return IssueWriteResult{}, err
	}
	changed := 0
	for {
		written, err := s.writeIssueAttemptOrDeadlockRetry(ctx, call)
		var contended *boardrank.Contended
		switch {
		case errors.As(err, &contended):
			if err := boardrank.WaitKey(ctx, pool, contended); err != nil {
				return IssueWriteResult{}, err
			}
		case errors.Is(err, boardrank.ErrPlanChanged):
			if changed++; changed == rankMoveAttempts {
				return IssueWriteResult{}, rankPlacementChanged()
			}
		default:
			return written, err
		}
	}
}

func TrimRankNeighbours(move *core.RankInput) {
	for _, neighbour := range []*string{move.After, move.Before} {
		if neighbour != nil {
			*neighbour = strings.TrimSpace(*neighbour)
		}
	}
}

func ProbeEqualMove(ctx context.Context, q core.Queryer, call core.IssueWriteCall) error {
	move := call.Fields.Rank
	if move == nil {
		return nil
	}
	plan, err := boardrank.PlanMove(ctx, q, call.RankVisibility, call.Key, move.After, move.Before)
	if _, refused := connwait.Refused(err); refused {
		return err
	}
	if err != nil || !plan.Equal {
		return nil
	}
	return refuseBoardRank(boardrank.ProbeOlderRelease(ctx, q))
}

func PlanBoardMove(ctx context.Context, q core.Queryer, call core.IssueWriteCall) (boardrank.Plan, error) {
	move := call.Fields.Rank
	if move == nil {
		return boardrank.Plan{}, nil
	}
	plan, err := boardrank.PlanMove(ctx, q, call.RankVisibility, call.Key, move.After, move.Before)
	if err == nil && plan.Equal {
		err = boardrank.ProbeOlderRelease(ctx, q)
	}
	return plan, refuseBoardRank(err)
}

func (s *Server) appendRankRunEvents(
	ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, actor model.Actor, moved string, rewritten []boardrank.Position, appended []*model.Event,
) ([]*model.Event, error) {
	if len(rewritten) == 0 {
		return appended, nil
	}
	keys := make([]string, len(rewritten))
	for i, issue := range rewritten {
		keys[i] = issue.Key
	}
	payloads, err := loadIssueEventPayloads(ctx, tx, keys)
	if err != nil {
		return nil, err
	}
	for _, key := range keys {
		payload, stored := payloads[key]
		if !stored {
			continue
		}
		payload.Changed = []string{"rank"}
		payload.Cause = &model.IssueEventCause{Kind: model.IssueEventCauseRank, Issue: moved}
		markParkUnchanged(&payload)
		event, err := s.QueueEvent(ledger, model.IssueUpdated.New(core.IssueOwner(key).Event(actor), actor, payload))
		if err != nil {
			return nil, err
		}
		appended = append(appended, event)
	}
	return appended, nil
}
