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

// PrepareIssueStatePatch takes the ordinary field write's locks without committing its transaction.
func (s *Server) PrepareIssueStatePatch(
	ctx context.Context, call IssueWriteCall, opened OpenedIssueWrite, reason *string,
	check func(model.Issue, *CloseBasisEdit) (*CloseCheckRead, error),
	prepared func(PreparedIssueWrite) (IssueWriteResult, error),
) (IssueWriteResult, error) {
	if err := s.prepareIssueRank(ctx, &call); err != nil {
		return IssueWriteResult{}, err
	}
	if err := GoingMutation(ctx).PrepareIssueWrite(ctx, opened.Tx); err != nil {
		return IssueWriteResult{}, err
	}
	read, err := ReadIssueWrite(ctx, opened.Tx, call)
	if err != nil {
		return IssueWriteResult{}, err
	}
	if err := probeEqualMove(ctx, opened.Tx, call); err != nil {
		return IssueWriteResult{}, err
	}
	if err := refuseP0BeforeSettlement(ctx, opened.Tx, call.Writer, call.Key, read.p0()); err != nil {
		return IssueWriteResult{}, err
	}
	if !personOrStatusRepair(call.Writer) {
		if err := s.unauthorizedCloseRefusal(ctx, opened.Tx, call, read); err != nil {
			return IssueWriteResult{}, err
		}
	}
	opened.closeCheck = check
	scope := &atomicIssuePatch{loneIssueWrite{server: s}, reason}
	return s.PrepareIssueWrite(ctx, call, read, opened, scope, prepared)
}
func (s *Server) prepareIssueRank(ctx context.Context, call *IssueWriteCall) error {
	move := call.Fields.Rank
	if move == nil {
		return nil
	}
	trimRankNeighbours(move)
	if move.After != nil || move.Before != nil {
		viewer, err := s.ViewerAt(ctx, call.Writer.Caller)
		if err != nil {
			return err
		}
		call.rankVisibility = access.VisibilityArgument(viewer)
	}
	return nil
}

func (s *Server) writeIssueWithRank(ctx context.Context, call IssueWriteCall) (IssueWriteResult, error) {
	if err := s.prepareIssueRank(ctx, &call); err != nil {
		return IssueWriteResult{}, err
	}
	var retry IssueRankRetry
	for {
		written, err := s.writeIssueAttemptOrDeadlockRetry(ctx, call)
		if again, err := retry.AfterAttempt(ctx, s, call.Key, call.Fields.Rank != nil, err); !again {
			return written, err
		}
	}
}

// IssueRankRetry handles rank errors after the attempt's transaction has released its locks.
type IssueRankRetry struct {
	changed, backOffs int
}

func (retry *IssueRankRetry) AfterAttempt(ctx context.Context, s *Server, key string, moving bool, err error) (bool, error) {
	var contended *boardrank.Contended
	var held *rankOrderOwnersHeld
	switch {
	case errors.As(err, &contended), errors.As(err, &held):
		if err := s.backOff(ctx, key, &retry.backOffs); err != nil {
			return false, err
		}
		pool, err := s.ReadyPool()
		if err == nil && contended != nil {
			err = boardrank.WaitKey(ctx, pool, contended)
		} else if err == nil {
			err = waitRankOrderOwners(ctx, pool, held)
		}
		return err == nil, err
	case moving && errors.Is(err, boardrank.ErrPlanChanged):
		if retry.changed++; retry.changed == rankMoveAttempts {
			return false, rankPlacementChanged()
		}
		return true, nil
	default:
		s.noteBackOffs(ctx, key, retry.backOffs)
		retry.backOffs = 0
		return false, err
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
