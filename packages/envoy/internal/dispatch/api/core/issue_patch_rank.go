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

type closeLockRetry struct {
	ctx  context.Context
	stop context.CancelFunc
}

func (s *Server) WriteIssue(ctx context.Context, call IssueWriteCall) (IssueWriteResult, error) {
	ctx = MarkDependencyWrites(WithCloseRequest(ctx, call.Key))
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
	var written IssueWriteResult
	err := s.CloseWindows(ctx, []string{call.Key}, map[string]*CloseCheckRead{call.Key: call.CloseRead}, CloseCheckAttempts, NewCloseWindowCounts(),
		func(ctx context.Context, _ string, read *CloseCheckRead) error {
			for {
				if err := ctx.Err(); err != nil {
					return err
				}
				if retry.ctx != nil && retry.ctx.Err() != nil {
					return CloseChecksChanged(call.Key, errCloseChecksUnconfirmed)
				}
				var err error
				call.CloseRead = read
				written, err = s.writeIssueWithRank(ctx, call)
				if !errors.Is(err, errCloseLocksContended) {
					return err
				}
				_ = s.Clock().Sleep(retry.ctx, closeLockRetryDelay)
				read = nil
			}
		})
	return written, s.RefuseWriteConflict(ctx, err)
}

func (s *Server) writeIssueWithRank(ctx context.Context, call IssueWriteCall) (IssueWriteResult, error) {
	move := call.Fields.Rank
	if move != nil {
		trimRankNeighbours(move)
		if move.After != nil || move.Before != nil {
			viewer, err := s.ViewerAt(ctx, call.Writer.Caller)
			if err != nil {
				return IssueWriteResult{}, err
			}
			call.rankVisibility = access.VisibilityArgument(viewer)
		}
	}
	changed, backOffs := 0, 0
	for {
		written, err := s.writeIssueAttemptOrDeadlockRetry(ctx, call)
		var contended *boardrank.Contended
		var held *rankOrderOwnersHeld
		switch {
		case errors.As(err, &contended), errors.As(err, &held):
			if err := s.backOff(ctx, call.Key, &backOffs); err != nil {
				return IssueWriteResult{}, err
			}
			pool, err := s.ReadyPool()
			if err == nil && contended != nil {
				err = boardrank.WaitKey(ctx, pool, contended)
			} else if err == nil {
				err = waitRankOrderOwners(ctx, pool, held)
			}
			if err != nil {
				return IssueWriteResult{}, err
			}
		case move != nil && errors.Is(err, boardrank.ErrPlanChanged):
			if changed++; changed == rankMoveAttempts {
				return IssueWriteResult{}, rankPlacementChanged()
			}
		default:
			s.noteBackOffs(ctx, call.Key, backOffs)
			return written, err
		}
	}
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
		event, err := s.QueueEvent(ledger, model.IssueUpdated.New(IssueOwner(key).Event(actor), actor, payload))
		if err != nil {
			return nil, err
		}
		appended = append(appended, event)
	}
	return appended, nil
}
