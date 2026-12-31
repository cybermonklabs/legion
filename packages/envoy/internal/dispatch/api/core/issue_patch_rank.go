package core

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/boardrank"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const rankMoveAttempts = 3

const CloseCheckAttempts = 3

const closeLockRetryWindow = 2 * time.Second

const closeLockRetryDelay = 100 * time.Millisecond

var errCloseLocksContended = errors.New("close locks contended after sampling an exact branch")

var errCloseBranchesOld = errors.New("the close waited for its project until its read of an exact branch was too old")

type closeLockRetry struct {
	ctx  context.Context
	stop context.CancelFunc
}

func (s *Server) WriteIssue(ctx context.Context, call IssueWriteCall) (IssueWriteResult, error) {
	ctx = MarkDependencyWrites(ctx)
	call.firstRead = &firstIssueRead{}
	retry := &closeLockRetry{}
	if call.Close != nil {
		call.closeRetry = retry
	}
	defer func() {
		if retry.stop != nil {
			retry.stop()
		}
	}()
	for changed := 0; changed < CloseCheckAttempts && ctx.Err() == nil && (retry.ctx == nil || retry.ctx.Err() == nil); {
		written, err := s.writeIssueWithRank(ctx, call)
		switch {
		case errors.Is(err, errCloseLocksContended):
			_ = s.Clock().Sleep(retry.ctx, closeLockRetryDelay)
		case errors.Is(err, errCloseBranchesOld):
			retry.stop()
			*retry = closeLockRetry{}
		case errors.Is(err, ErrStaleCloseChecks):
			changed++
		default:
			return written, s.RefuseWriteConflict(ctx, err)
		}
		call.CloseRead = nil
	}
	if err := ctx.Err(); err != nil {
		return IssueWriteResult{}, err
	}
	return IssueWriteResult{}, CloseCheckInputsChanged(call.Key)
}

func (s *Server) writeIssueWithRank(ctx context.Context, call IssueWriteCall) (IssueWriteResult, error) {
	move := call.Fields.Rank
	if move == nil {
		return s.writeIssueAttemptOrDeadlockRetry(ctx, call)
	}
	trimRankNeighbours(move)
	if move.After != nil || move.Before != nil {
		viewer, err := s.ViewerAt(ctx, call.Writer.Caller)
		if err != nil {
			return IssueWriteResult{}, err
		}
		call.rankVisibility = access.VisibilityArgument(viewer)
	}
	for range rankMoveAttempts {
		written, err := s.writeIssueAttemptOrDeadlockRetry(ctx, call)
		if !errors.Is(err, boardrank.ErrPlanChanged) {
			return written, err
		}
	}
	return IssueWriteResult{}, rankPlacementChanged()
}

func trimRankNeighbours(move *RankInput) {
	for _, neighbour := range []*string{move.After, move.Before} {
		if neighbour != nil {
			*neighbour = strings.TrimSpace(*neighbour)
		}
	}
}

func probeEqualMove(ctx context.Context, q Queryer, call IssueWriteCall) error {
	move := call.Fields.Rank
	if move == nil {
		return nil
	}
	plan, err := boardrank.PlanMove(ctx, q, call.rankVisibility, call.Key, move.After, move.Before)
	if err != nil || !plan.Equal {
		return nil
	}
	return refuseBoardRank(boardrank.ProbeOlderRelease(ctx, q))
}

func planBoardMove(ctx context.Context, q Queryer, call IssueWriteCall) (boardrank.Plan, error) {
	move := call.Fields.Rank
	if move == nil {
		return boardrank.Plan{}, nil
	}
	plan, err := boardrank.PlanMove(ctx, q, call.rankVisibility, call.Key, move.After, move.Before)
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
		event, err := s.QueueEvent(ledger, model.IssueUpdated.New(IssueOwner(key).Event("", actor, nil), actor, payload))
		if err != nil {
			return nil, err
		}
		appended = append(appended, event)
	}
	return appended, nil
}
