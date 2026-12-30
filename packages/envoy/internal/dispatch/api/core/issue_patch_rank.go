package core

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/boardrank"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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
	seenBlockers, err := s.seenBlockersForLongLists(ctx, call)
	if err != nil {
		return IssueWriteResult{}, err
	}
	call.seenBlockers = seenBlockers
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
			delay := s.Clock().NewTimer(closeLockRetryDelay)
			select {
			case <-delay.C():
			case <-retry.ctx.Done():
			}
			delay.Stop()
		case errors.Is(err, ErrStaleCloseChecks):
			changed++
		default:
			return written, err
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
	for _, neighbour := range []*string{move.After, move.Before} {
		if neighbour != nil {
			*neighbour = strings.TrimSpace(*neighbour)
		}
	}
	if move.After != nil || move.Before != nil {
		viewer, err := s.ViewerAt(ctx, call.Writer.Caller)
		if err != nil {
			return IssueWriteResult{}, err
		}
		call.rankVisibility = access.VisibilityArgument(viewer)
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

func (s *Server) probeEqualMove(ctx context.Context, call IssueWriteCall) error {
	move := call.Fields.Rank
	if move == nil {
		return nil
	}
	pool, err := s.ReadyPool()
	if err != nil {
		return err
	}
	plan, err := boardrank.PlanMove(ctx, pool, call.rankVisibility, call.Key, move.After, move.Before)
	if err != nil || !plan.Equal {
		return nil
	}
	return refuseBoardRank(boardrank.ProbeOlderRelease(ctx, pool))
}

func planBoardMove(ctx context.Context, tx pgx.Tx, call IssueWriteCall) (boardrank.Plan, error) {
	move := call.Fields.Rank
	if move == nil {
		return boardrank.Plan{}, nil
	}
	plan, err := boardrank.PlanMove(ctx, tx, call.rankVisibility, call.Key, move.After, move.Before)
	if err == nil && plan.Equal {
		err = boardrank.ProbeOlderRelease(ctx, tx)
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
	var payloads map[string]model.IssueEventPayload
	err := store.AsOwnerIn(ctx, tx, store.OwnerRecordsIssueWrites, func(q store.Queryer) error {
		var err error
		payloads, err = loadIssueEventPayloads(ctx, q, keys)
		return err
	})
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
		event, err := s.queueDerivedIssueEvent(ctx, tx, ledger, IssueOwner(key).Event("issue.updated", actor, payload))
		if err != nil {
			return nil, err
		}
		if event != nil {
			appended = append(appended, event)
		}
	}
	return appended, nil
}

func (s *Server) preflightIssueWriteTargets(ctx context.Context, call IssueWriteCall, waits IssueWaitsInput, parentKey string) error {
	rank := call.Fields.Rank
	if parentKey == "" && len(waits.targets) == 0 && rank == nil {
		return nil
	}
	return s.ReadIssueWritePreflight(ctx, func(q Queryer) error {
		if parentKey != "" || len(waits.targets) > 0 {
			if _, err := foreignDependencyTargets(ctx, q, "", call.Writer.CallerProject, waits, parentKey); err != nil {
				return err
			}
		}
		if rank == nil {
			return nil
		}
		for _, neighbour := range []*string{rank.After, rank.Before} {
			if neighbour == nil {
				continue
			}
			key := strings.TrimSpace(*neighbour)
			if key == "" || key == call.Key {
				return refuseBoardRank(boardrank.ErrSelfNeighbour)
			}
			rows, err := readDependencyKeys(ctx, q, []string{key})
			if err != nil {
				return err
			}
			row := rows[0]
			if row.project == "" || !ReferenceSeen(ctx)(row.project) {
				return refuseBoardRank(boardrank.ErrMissingNeighbour)
			}
		}
		return nil
	})
}

func (s *Server) seenBlockersForLongLists(ctx context.Context, call IssueWriteCall) ([]string, error) {
	longest := len(call.Fields.Waits.targets)
	for _, list := range []*[]string{call.Fields.NeedsAdd, call.Fields.NeedsRemove} {
		if list != nil {
			longest = max(longest, len(*list))
		}
	}
	if longest <= contracts.MaxIssueBlockers {
		return nil, nil
	}
	var seen []string
	err := s.ReadIssueWritePreflight(ctx, func(q Queryer) error {
		rows, err := q.Query(ctx, `select target_key from issue_links where issue_key = $1 and kind = 'blocked_by'`, call.Key)
		if err != nil {
			return err
		}
		held, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		seen, err = visibleBlockers(ctx, q, call.Writer.CallerProject, held)
		return err
	})
	if err != nil || len(seen) <= contracts.MaxIssueBlockers {
		return nil, err
	}
	return seen, nil
}

func (s *Server) ReadIssueWritePreflight(ctx context.Context, read func(Queryer) error) error {
	pool, err := s.ReadyPool()
	if err != nil {
		return err
	}
	if AdmittedIssueWriteProject(ctx) == "" {
		return read(pool)
	}
	tx, err := s.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	return read(tx)
}
