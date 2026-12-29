package api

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

const closeCheckAttempts = 3

const closeLockRetryWindow = 2 * time.Second
const closeLockRetryDelay = 100 * time.Millisecond

var errCloseLocksContended = errors.New("close locks contended after sampling an exact branch")

type closeLockRetry struct {
	ctx  context.Context
	stop context.CancelFunc
}

func (s *server) writeIssue(ctx context.Context, call issueWriteCall) (issueWriteResult, error) {
	return s.writeIssueReadAgain(ctx, call, nil)
}

func (s *server) writeIssueReadAgain(ctx context.Context, call issueWriteCall, readAgain func(context.Context) (*closeCheckRead, error)) (issueWriteResult, error) {
	ctx = withCloseRequest(ctx)
	retry := &closeLockRetry{}
	if call.close != nil {
		call.closeRetry = retry
	}
	defer func() {
		if retry.stop != nil {
			retry.stop()
		}
	}()
	var written issueWriteResult
	err := s.closeWindows(ctx, []string{call.key}, map[string]*closeCheckRead{call.key: call.closeRead}, closeCheckAttempts,
		func(ctx context.Context, _ string, read *closeCheckRead) error {
			for {
				if err := ctx.Err(); err != nil {
					return err
				}
				if retry.ctx != nil && retry.ctx.Err() != nil {
					return closeCheckInputsChanged(call.key)
				}
				var err error
				if read == nil && readAgain != nil {
					if read, err = readAgain(ctx); err != nil {
						return err
					}
				}
				call.closeRead = read
				written, err = s.writeIssueWithRank(ctx, call)
				if !errors.Is(err, errCloseLocksContended) {
					return err
				}
				delay := s.clock().NewTimer(closeLockRetryDelay)
				select {
				case <-delay.C():
				case <-retry.ctx.Done():
				}
				delay.Stop()
				read = nil
			}
		})
	return written, err
}

func (s *server) writeIssueWithRank(ctx context.Context, call issueWriteCall) (issueWriteResult, error) {
	move := call.fields.Rank
	if move == nil {
		return s.writeIssueAttemptOrDeadlockRetry(ctx, call)
	}
	for _, neighbour := range []*string{move.After, move.Before} {
		if neighbour != nil {
			*neighbour = strings.TrimSpace(*neighbour)
		}
	}
	if move.After != nil || move.Before != nil {
		viewer, err := s.viewerAt(ctx, call.writer.caller)
		if err != nil {
			return issueWriteResult{}, err
		}
		call.rankVisibility = access.VisibilityArgument(viewer)
	}
	pool, err := s.readyPool()
	if err != nil {
		return issueWriteResult{}, err
	}
	changed := 0
	for {
		written, err := s.writeIssueAttemptOrDeadlockRetry(ctx, call)
		var contended *boardrank.Contended
		switch {
		case errors.As(err, &contended):
			if err := boardrank.WaitKey(ctx, pool, contended); err != nil {
				return issueWriteResult{}, err
			}
		case errors.Is(err, boardrank.ErrPlanChanged):
			if changed++; changed == rankMoveAttempts {
				return issueWriteResult{}, rankPlacementChanged()
			}
		default:
			return written, err
		}
	}
}

func (s *server) probeEqualMove(ctx context.Context, call issueWriteCall) error {
	move := call.fields.Rank
	if move == nil {
		return nil
	}
	pool, err := s.readyPool()
	if err != nil {
		return err
	}
	plan, err := boardrank.PlanMove(ctx, pool, call.rankVisibility, call.key, move.After, move.Before)
	if err != nil || !plan.Equal {
		return nil
	}
	return refuseBoardRank(boardrank.ProbeOlderRelease(ctx, pool))
}

func planBoardMove(ctx context.Context, tx pgx.Tx, call issueWriteCall) (boardrank.Plan, error) {
	move := call.fields.Rank
	if move == nil {
		return boardrank.Plan{}, nil
	}
	plan, err := boardrank.PlanMove(ctx, tx, call.rankVisibility, call.key, move.After, move.Before)
	if err == nil && plan.Equal {
		err = boardrank.ProbeOlderRelease(ctx, tx)
	}
	return plan, refuseBoardRank(err)
}

func (s *server) appendRankRunEvents(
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
		event, err := s.queueEvent(ledger, issueOwner(key).event("issue.updated", actor, payload))
		if err != nil {
			return nil, err
		}
		appended = append(appended, event)
	}
	return appended, nil
}
