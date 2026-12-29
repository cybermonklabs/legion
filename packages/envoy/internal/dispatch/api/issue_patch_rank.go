package api

import (
	"context"
	"errors"
	"math/rand/v2"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/boardrank"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const rankMoveAttempts = 3

const renumberRetryWindow = 5 * time.Second
const renumberRetryDelay = 20 * time.Millisecond

const closeCheckAttempts = 3

const closeLockRetryWindow = 2 * time.Second
const closeLockRetryDelay = 100 * time.Millisecond

var errCloseLocksContended = errors.New("close locks contended after sampling an exact branch")

type closeLockRetry struct {
	ctx  context.Context
	stop context.CancelFunc
}

func (s *server) writeIssue(ctx context.Context, call issueWriteCall) (issueWriteResult, error) {
	retry := &closeLockRetry{}
	if call.close != nil {
		call.closeRetry = retry
	}
	defer func() {
		if retry.stop != nil {
			retry.stop()
		}
	}()
	for changed := 0; changed < closeCheckAttempts && ctx.Err() == nil && (retry.ctx == nil || retry.ctx.Err() == nil); {
		written, err := s.writeIssueWithRank(ctx, call)
		switch {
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
	}
	if err := ctx.Err(); err != nil {
		return issueWriteResult{}, err
	}
	return issueWriteResult{}, closeCheckInputsChanged(call.key)
}

func (s *server) writeIssueWithRank(ctx context.Context, call issueWriteCall) (issueWriteResult, error) {
	move := call.fields.Rank
	if move == nil {
		return s.writeIssueAttemptOrDeadlockRetry(ctx, call)
	}
	call.renumberBy = s.clock().Now().Add(renumberRetryWindow)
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
		case errors.Is(err, errRenumberWindowSpent):
			return issueWriteResult{}, renumberWindowSpent()
		case errors.As(err, &contended) && contended.Renumber:
			left := call.renumberBy.Sub(s.clock().Now())
			if left <= 0 {
				return issueWriteResult{}, renumberWindowSpent()
			}
			delay := s.clock().NewTimer(min(renumberRetryDelay+rand.N(renumberRetryDelay), left))
			select {
			case <-delay.C():
			case <-ctx.Done():
				delay.Stop()
				return issueWriteResult{}, ctx.Err()
			}
		case errors.As(err, &contended):
			waitCtx, stop := s.clock().WithDeadline(ctx, call.renumberBy)
			err := boardrank.WaitKey(waitCtx, pool, contended)
			stop()
			if err != nil && ctx.Err() == nil && waitCtx.Err() != nil {
				return issueWriteResult{}, renumberWindowSpent()
			}
			if err != nil {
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

var errRenumberWindowSpent = errors.New("the window of a move that gives other issues new ranks ended before it wrote")

type renumberWindow struct {
	ctx    context.Context
	state  atomic.Int32
	cancel context.CancelCauseFunc
	timer  clock.Timer
}

const (
	renumberWindowOpen int32 = iota
	renumberWindowEnded
	renumberWindowHeld
)

func (s *server) openRenumberWindow(ctx context.Context, by time.Time) (*renumberWindow, error) {
	left := by.Sub(s.clock().Now())
	if left <= 0 {
		return nil, errRenumberWindowSpent
	}
	bounded, cancel := context.WithCancelCause(ctx)
	w := &renumberWindow{ctx: bounded, cancel: cancel}
	w.timer = s.clock().AfterFunc(left, func() {
		if w.state.CompareAndSwap(renumberWindowOpen, renumberWindowEnded) {
			cancel(errRenumberWindowSpent)
		}
	})
	return w, nil
}

func (w *renumberWindow) hold() error {
	if w == nil || w.state.CompareAndSwap(renumberWindowOpen, renumberWindowHeld) {
		return nil
	}
	return errRenumberWindowSpent
}

func (w *renumberWindow) close(attemptErr *error) {
	if w == nil {
		return
	}
	w.timer.Stop()
	if w.state.Load() == renumberWindowEnded && *attemptErr != nil {
		*attemptErr = errRenumberWindowSpent
	}
	if w.state.Load() != renumberWindowHeld {
		w.cancel(nil)
	}
}

func (s *server) probeRenumberingMove(ctx context.Context, call issueWriteCall) error {
	move := call.fields.Rank
	if move == nil {
		return nil
	}
	pool, err := s.readyPool()
	if err != nil {
		return err
	}
	plan, err := boardrank.PlanMove(ctx, pool, call.rankVisibility, call.key, move.After, move.Before)
	if err != nil || !plan.Renumber {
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
	if err == nil && plan.Renumber {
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
