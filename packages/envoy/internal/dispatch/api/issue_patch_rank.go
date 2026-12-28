package api

import (
	"context"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/boardrank"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const rankMoveAttempts = 3

const closeCheckAttempts = 3

func (s *server) writeIssue(ctx context.Context, call issueWriteCall) (issueWriteResult, error) {
	seenBlockers, err := s.seenBlockersForLongLists(ctx, call)
	if err != nil {
		return issueWriteResult{}, err
	}
	call.seenBlockers = seenBlockers
	if err := s.preflightIssueWriteTargets(ctx, call); err != nil {
		return issueWriteResult{}, err
	}
	for range closeCheckAttempts {
		written, err := s.writeIssueWithRank(ctx, call)
		if !errors.Is(err, errStaleCloseChecks) {
			return written, err
		}
		call.closeRead = nil
	}
	return issueWriteResult{}, closeCheckInputsChanged(call.key)
}

func (s *server) writeIssueWithRank(ctx context.Context, call issueWriteCall) (issueWriteResult, error) {
	move := call.fields.Rank
	if move == nil {
		return s.writeIssueAttempt(ctx, call)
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
		written, err := s.writeIssueAttempt(ctx, call)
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
		event, err := s.queueDerivedIssueEvent(ctx, tx, ledger, issueOwner(key).event("issue.updated", actor, payload))
		if err != nil {
			return nil, err
		}
		if event != nil {
			appended = append(appended, event)
		}
	}
	return appended, nil
}

func (s *server) preflightIssueWriteTargets(ctx context.Context, call issueWriteCall) error {
	if !viewerHidesRows(ctx) {
		return nil
	}
	input := call.fields
	parent, _, err := parseIssueParent(input.Parent)
	if err != nil {
		return err
	}
	waits, err := resolveIssueWaits(input.waits, call.seenBlockers...)
	if err != nil {
		return err
	}
	adds, _, err := normalizeNeedsChange(input.NeedsAdd, input.NeedsRemove, call.seenBlockers)
	if err != nil {
		return err
	}
	if input.NeedsAdd != nil {
		waits = needsAddWaits(adds)
	}
	parentKey := ""
	if parent != nil {
		parentKey = *parent
	}
	if parentKey == "" && len(waits.targets) == 0 && input.Rank == nil {
		return nil
	}
	return s.readIssueWritePreflight(ctx, func(q queryer) error {
		if parentKey != "" || len(waits.targets) > 0 {
			if _, err := foreignDependencyTargets(ctx, q, "", call.writer.callerProject, waits, parentKey); err != nil {
				return err
			}
		}
		if input.Rank == nil {
			return nil
		}
		for _, neighbour := range []*string{input.Rank.After, input.Rank.Before} {
			if neighbour == nil {
				continue
			}
			key := strings.TrimSpace(*neighbour)
			if key == "" || key == call.key {
				return refuseBoardRank(boardrank.ErrSelfNeighbour)
			}
			rows, err := readDependencyKeys(ctx, q, []string{key})
			if err != nil {
				return err
			}
			row := rows[0]
			if row.project == "" || !referenceSeen(ctx)(row.project) {
				return refuseBoardRank(boardrank.ErrMissingNeighbour)
			}
		}
		return nil
	})
}

func (s *server) seenBlockersForLongLists(ctx context.Context, call issueWriteCall) ([]string, error) {
	longest := len(call.fields.waits.targets)
	for _, list := range []*[]string{call.fields.NeedsAdd, call.fields.NeedsRemove} {
		if list != nil {
			longest = max(longest, len(*list))
		}
	}
	if longest <= contracts.MaxIssueBlockers {
		return nil, nil
	}
	var seen []string
	err := s.readIssueWritePreflight(ctx, func(q queryer) error {
		rows, err := q.Query(ctx, `select target_key from issue_links where issue_key = $1 and kind = 'blocked_by'`, call.key)
		if err != nil {
			return err
		}
		held, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		seen, err = visibleBlockers(ctx, q, call.writer.callerProject, held)
		return err
	})
	if err != nil || len(seen) <= contracts.MaxIssueBlockers {
		return nil, err
	}
	return seen, nil
}

func (s *server) readIssueWritePreflight(ctx context.Context, read func(queryer) error) error {
	pool, err := s.readyPool()
	if err != nil {
		return err
	}
	if admittedIssueWriteProject(ctx) == "" {
		return read(pool)
	}
	tx, err := s.begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	return read(tx)
}
