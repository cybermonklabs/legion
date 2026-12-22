package api

import (
	"context"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/boardrank"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// rankMoveAttempts is how many times a move plans again because its placement changed under its
// locks (boardrank.ErrPlanChanged: a new run member, another issue beside a lone named neighbour,
// or an ordinary placement where its hold read one between equal neighbours) before it answers 409
// RANK_CONTENDED. A wait for a held rank key spends none of them.
const rankMoveAttempts = 3

// writeIssue is the PATCH's write core (writeIssueAttempt), run again where a move must start
// over: a move between equal neighbours after a rank key it tried was held, once the attempt has
// rolled back and the key has been waited for alone, outside any transaction (boardrank.WaitKey),
// and any move after its placement changed under its locks. The request's context bounds the
// attempts; a held key alone never answers an error.
func (s *server) writeIssue(ctx context.Context, call issueWriteCall) (issueWriteResult, error) {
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
		// The neighbours are held to the request's one read of what the writer sees (viewerAt),
		// the read the sight gate made of the request's caller, so a move resolves its caller no
		// second time.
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

// probeEqualMove is the rollout refusal (boardrank.ProbeOlderRelease) of a move that closes the
// issue: a move between equal neighbours while a live process of an earlier release serves
// answers 409 RANK_CONTENDED. Such an attempt runs it first, on a plan read outside its
// transaction, before the close's settlement commits anything, so a refused close has written
// nothing. Every other attempt answers its refusals from the plan in its transaction
// (planBoardMove). A plan this read cannot make leaves its answer to the attempt's own plan. A
// write that moves nothing reads nothing.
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

// holdPlanOfMove is where call's move lands (boardrank.PlanMove), read on the pool before the
// attempt's hold (patchHold), which holds the owners the plan adds and, for an ordinary move, the
// rank key, so the transaction's own plan, read again before any lock, waits for none of them.
// planned is false where the write moves nothing and where the plan refuses the move, which the
// transaction's plan then answers before it takes any lock; a read that fails otherwise answers its
// error.
func holdPlanOfMove(ctx context.Context, pool *store.Pool, call issueWriteCall) (plan boardrank.Plan, planned bool, err error) {
	move := call.fields.Rank
	if move == nil {
		return boardrank.Plan{}, false, nil
	}
	plan, err = boardrank.PlanMove(ctx, pool, call.rankVisibility, call.key, move.After, move.Before)
	switch {
	case err == nil:
		return plan, true, nil
	case errors.Is(err, pgx.ErrNoRows), errors.Is(err, boardrank.ErrSelfNeighbour), errors.Is(err, boardrank.ErrMissingNeighbour),
		errors.Is(err, boardrank.ErrUnordered), errors.Is(err, boardrank.ErrPlanChanged):
		return boardrank.Plan{}, false, nil
	}
	return boardrank.Plan{}, false, err
}

// planBoardMove is the first step of a move in the attempt's transaction, before any lock: where
// the issue lands (boardrank.PlanMove), with its refusals, and for a move between equal neighbours
// the rollout refusal, since this plan, not the earlier read of a close (probeEqualMove), picks
// the equal path. A write that moves nothing plans nothing (the zero Plan).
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

// appendRankRunEvents queues on ledger one issue.updated on each issue whose rank a move between
// equal neighbours rewrote, after the move's own events, and answers appended with them: its
// changed is rank, its actor the move's writer and its cause the moved issue
// (model.IssueEventCause), so it names no other issue of the run and a reader of a project the
// writer may not see learns no more than the move's key. The writer holds each issue's owner lock
// (boardrank.Plan.Owners). It reads every payload, ancestors included, in one statement
// (loadIssueEventPayloads), however many issues the run holds.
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
		event, err := s.queueEvent(ledger, issueOwner(key).event("issue.updated", actor, payload))
		if err != nil {
			return nil, err
		}
		appended = append(appended, event)
	}
	return appended, nil
}
