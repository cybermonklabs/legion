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

type firstIssueRead struct {
	done, foldUnseen bool
	absent           map[string]bool
}

func (first *firstIssueRead) once(ctx context.Context, q Queryer, writer IssueWriter, read *issueWriteRead) error {
	if !first.done {
		if err := first.look(ctx, q, writer, *read); err != nil {
			return err
		}
	}
	read.waits.absent, read.targets.absent = first.absent, first.absent
	read.parentAbsent = first.absent[read.parentKey]
	if read.fold != nil {
		read.fold.unseen = first.foldUnseen
	}
	return nil
}

func (first *firstIssueRead) look(ctx context.Context, q Queryer, writer IssueWriter, read issueWriteRead) error {
	if read.fold != nil {
		sees, err := read.fold.seesTarget(ctx, q, writer)
		if err != nil {
			return err
		}
		first.foldUnseen = !sees
	}
	keys := read.targets.targets
	if read.parentKey != "" {
		keys = append([]string{read.parentKey}, keys...)
	}
	named, err := readDependencyKeys(ctx, q, keys)
	if err != nil {
		return err
	}
	first.absent = map[string]bool{}
	for _, issue := range named {
		if issue.project == "" {
			first.absent[issue.key] = true
		}
	}
	first.done = true
	return nil
}

func (s *Server) WriteIssue(ctx context.Context, call IssueWriteCall) (IssueWriteResult, error) {
	call.firstRead = &firstIssueRead{}
	if namesLongBlockerList(call) {
		if err := s.ReadIssueWritePreflight(ctx, func(q Queryer) (err error) {
			call.seenBlockers, err = seenBlockersForLongLists(ctx, q, call)
			return err
		}); err != nil {
			return IssueWriteResult{}, err
		}
	}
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
	trimRankNeighbours(move)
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

func namesLongBlockerList(call IssueWriteCall) bool {
	longest := len(call.Fields.Waits.targets)
	for _, list := range []*[]string{call.Fields.NeedsAdd, call.Fields.NeedsRemove} {
		if list != nil {
			longest = max(longest, len(*list))
		}
	}
	return longest > contracts.MaxIssueBlockers
}

func seenBlockersForLongLists(ctx context.Context, q Queryer, call IssueWriteCall) ([]string, error) {
	rows, err := q.Query(ctx, `select target_key from issue_links where issue_key = $1 and kind = 'blocked_by'`, call.Key)
	if err != nil {
		return nil, err
	}
	held, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	seen, err := visibleBlockers(ctx, q, call.Writer.CallerProject, held)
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
