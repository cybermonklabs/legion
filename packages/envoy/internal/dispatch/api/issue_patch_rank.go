package api

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/boardrank"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const rankMoveAttempts = 3

const closeCheckAttempts = 3

const closeLockRetryWindow = 2 * time.Second
const closeLockRetryDelay = 100 * time.Millisecond

var errCloseLocksContended = errors.New("close locks contended after sampling an exact branch")
var errVerifiedCloseNeedsOwners = errors.New("take the owners of a writable verified close")

var errEligibilityOwnersChanged = errors.New("the issues that wait for this issue changed between planning and writing")

type closeLockRetry struct {
	ctx                context.Context
	stop               context.CancelFunc
	verified           *verifiedCloseCheckRead
	resetForRecipients bool
}

func (r *closeLockRetry) clearWindow() {
	if r.stop != nil {
		r.stop()
	}
	r.ctx = nil
	r.stop = nil
}

func (s *server) writeIssue(ctx context.Context, call issueWriteCall) (issueWriteResult, error) {
	retry := &closeLockRetry{}
	if call.close != nil {
		call.closeRetry = retry
	}
	defer retry.clearWindow()
	for changed := 0; changed < closeCheckAttempts && ctx.Err() == nil && (retry.ctx == nil || retry.ctx.Err() == nil); {
		written, err := s.writeIssueWithRank(ctx, call)
		switch {
		case errors.Is(err, errVerifiedCloseNeedsOwners):
			if retry.ctx != nil && !retry.resetForRecipients {
				retry.clearWindow()
				retry.resetForRecipients = true
			}
			continue
		case errors.Is(err, errCloseLocksContended):
			delay := s.clock().NewTimer(closeLockRetryDelay)
			select {
			case <-delay.C():
			case <-retry.ctx.Done():
			}
			delay.Stop()
		case errors.Is(err, errStaleCloseChecks):
			changed++
		default:
			return written, err
		}
		call.closeRead = nil
		retry.verified = nil
	}
	if err := ctx.Err(); err != nil {
		return issueWriteResult{}, err
	}
	return issueWriteResult{}, closeCheckInputsChanged(call.key)
}

func (s *server) writeIssueWithRank(ctx context.Context, call issueWriteCall) (issueWriteResult, error) {
	move := call.fields.Rank
	if move != nil {
		for _, neighbour := range []*string{move.After, move.Before} {
			if neighbour != nil {
				*neighbour = strings.TrimSpace(*neighbour)
			}
		}
	}
	if move != nil && (move.After != nil || move.Before != nil) {
		viewer, err := s.viewerAt(ctx, call.writer.caller)
		if err != nil {
			return issueWriteResult{}, err
		}
		call.rankVisibility = access.VisibilityArgument(viewer)
	}
	changed := 0
	for {
		written, err := s.writeIssueAttemptOrDeadlockRetry(ctx, call)
		var contended *boardrank.Contended
		var projectContended *issueWriteProjectContended
		switch {
		case errors.As(err, &contended):
			pool, err := s.readyPool()
			if err != nil {
				return issueWriteResult{}, err
			}
			if err := boardrank.WaitKey(ctx, pool, contended); err != nil {
				return issueWriteResult{}, err
			}
		case errors.As(err, &projectContended):
			pool, err := s.readyPool()
			if err != nil {
				return issueWriteResult{}, err
			}
			if err := store.LockOwner(ctx, pool, projectContended.owner); err != nil {
				return issueWriteResult{}, err
			}
			if retry := call.closeRetry; retry != nil {
				// The project owner wait ran outside the write. Sample again before
				// taking owners, without consuming an attempt for changed checks.
				retry.clearWindow()
				retry.verified = nil
				retry.resetForRecipients = false
			}
		case errors.Is(err, errEligibilityOwnersChanged):
			if changed++; changed == rankMoveAttempts {
				return issueWriteResult{}, errorf(apicode.ParentContended,
					"the issues that wait for %s changed while this request took its locks. Read the issue and retry.", call.key)
			}
		case errors.Is(err, boardrank.ErrPlanChanged):
			if changed++; changed == rankMoveAttempts {
				if mutation := goingMutation(ctx); move == nil && (mutation == nil || mutation.rank == nil) {
					return issueWriteResult{}, errorf(apicode.ParentContended, "%s's related issues kept changing while this request ran; nothing changed, so retry", call.key)
				}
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
