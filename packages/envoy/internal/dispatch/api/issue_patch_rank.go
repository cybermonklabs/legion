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
	"github.com/sjawhar/envoy/internal/dispatch/store"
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
	mutation := goingMutation(ctx)
	if move == nil && (mutation == nil || mutation.rank == nil) {
		return s.writeIssueAttemptOrDeadlockRetry(ctx, call)
	}
	if move != nil {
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
	}
	pool, err := s.readyPool()
	if err != nil {
		return issueWriteResult{}, err
	}
	changed := 0
	for {
		written, err := s.writeIssueAttemptOrDeadlockRetry(ctx, call)
		waiting, waitErr := waitRankWriteLocks(ctx, pool, err)
		if waiting {
			if waitErr != nil {
				return issueWriteResult{}, waitErr
			}
			continue
		}
		switch {
		case errors.Is(err, boardrank.ErrPlanChanged):
			if changed++; changed == rankMoveAttempts {
				return issueWriteResult{}, rankPlacementChanged()
			}
		default:
			return written, err
		}
	}
}

type rankOwnersContended struct {
	owners []store.Owner
}

func (c *rankOwnersContended) Error() string {
	return "owners of a board rank write are held"
}

func (s *server) lockRankWriteOwners(ctx context.Context, tx pgx.Tx, rankHeld bool, owners ...model.Event) error {
	if !rankHeld {
		return s.deps.Events.LockOwners(ctx, tx, owners...)
	}
	locks := make([]store.Owner, 0, len(owners))
	for _, event := range owners {
		owner := store.OwnerOf(event.IssueKey, event.ArtifactID)
		if owner == nil {
			locks = append(locks, store.ProjectOwner(*event.ProjectKey))
		} else {
			locks = append(locks, *owner)
		}
	}
	held, err := store.TryLockOwners(ctx, tx, locks...)
	if err != nil {
		return err
	}
	taken := make(map[store.Owner]bool, len(held))
	for _, owner := range held {
		taken[owner] = true
	}
	var missing []store.Owner
	for _, owner := range locks {
		if !taken[owner] {
			missing = append(missing, owner)
		}
	}
	if len(missing) != 0 {
		return &rankOwnersContended{owners: missing}
	}
	return nil
}

func waitRankWriteLocks(ctx context.Context, pool *store.Pool, err error) (bool, error) {
	var rank *boardrank.Contended
	var owners *rankOwnersContended
	switch {
	case errors.As(err, &rank):
		return true, boardrank.WaitKey(ctx, pool, rank)
	case errors.As(err, &owners):
		tx, err := pool.Begin(ctx)
		if err != nil {
			return true, err
		}
		defer tx.Rollback(context.WithoutCancel(ctx))
		return true, store.LockOwners(ctx, tx, owners.owners...)
	default:
		return false, err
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
