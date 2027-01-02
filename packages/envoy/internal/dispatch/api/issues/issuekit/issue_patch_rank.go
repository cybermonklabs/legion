package issuekit

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/boardrank"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const rankMoveAttempts = 3

const CloseCheckAttempts = 3

func (s *Server) WriteIssue(ctx context.Context, call core.IssueWriteCall) (IssueWriteResult, error) {
	ctx, ended := core.CountTreesOfIssue(ctx, call.Key)
	defer ended()
	call.FirstRead = &core.FirstIssueRead{}
	var noConnection time.Time
	for changed := 0; changed < CloseCheckAttempts && ctx.Err() == nil; {
		written, err := s.writeIssueWithRank(ctx, call)
		waited := errors.Is(err, store.ErrAcquireWait)
		switch {
		case waited && noConnection.IsZero():
			noConnection = s.Clock().Now()
		case waited:
		case errors.Is(err, core.ErrCloseBranchesOld):
		case errors.Is(err, core.ErrStaleCloseChecks):
			changed++
		default:
			return written, s.RefuseWriteConflict(ctx, err)
		}
		if !waited {
			noConnection = time.Time{}
		} else if s.Clock().Now().Sub(noConnection) >= core.CloseSampleAge {
			break
		} else {
			_ = s.Clock().Sleep(ctx, core.CloseConnectionRetryDelay)
		}
		call.CloseRead = nil
	}
	if err := ctx.Err(); err != nil {
		return IssueWriteResult{}, err
	}
	return IssueWriteResult{}, CloseCheckInputsChanged(call.Key)
}

func (s *Server) writeIssueWithRank(ctx context.Context, call core.IssueWriteCall) (IssueWriteResult, error) {
	move := call.Fields.Rank
	if move == nil {
		return s.writeIssueAttempt(ctx, call)
	}
	TrimRankNeighbours(move)
	for range rankMoveAttempts {
		written, err := s.writeIssueAttempt(ctx, call)
		if !errors.Is(err, boardrank.ErrPlanChanged) {
			return written, err
		}
	}
	if err := requireRankNeighboursSeen(ctx, s.Database(), call); err != nil {
		return IssueWriteResult{}, err
	}
	return IssueWriteResult{}, rankPlacementChanged()
}

func TrimRankNeighbours(move *core.RankInput) {
	for _, neighbour := range []*string{move.After, move.Before} {
		if neighbour != nil {
			*neighbour = strings.TrimSpace(*neighbour)
		}
	}
}

var rankNeighboursSeenStatement = `with writer as materialized (select ` + access.ResolveArgumentSQL("$3") + ` as arg)
	select count(*) from issues n cross join writer
	where n.key = any($1::text[])
		and (n.project_key = (select m.project_key from issues m where m.key = $2) or ` + access.IssueProjectClause("n.key", "writer.arg") + `)`

func rankNeighboursSeen(ctx context.Context, q core.Queryer, call core.IssueWriteCall) (bool, error) {
	move := call.Fields.Rank
	if move == nil {
		return true, nil
	}
	named := boardrank.NamedNeighbourKeys(call.Key, move.After, move.Before)
	if len(named) == 0 {
		return true, nil
	}
	credential, err := access.CredentialArgument(call.Writer.Caller)
	if err != nil {
		return false, err
	}
	defer core.AuthTimeOf(ctx).Span()()
	var seen int
	if err := q.QueryRow(ctx, rankNeighboursSeenStatement, named, call.Key, credential).Scan(&seen); err != nil {
		return false, err
	}
	return seen == len(named), nil
}

func requireRankNeighboursSeen(ctx context.Context, q core.Queryer, call core.IssueWriteCall) error {
	seen, err := rankNeighboursSeen(ctx, q, call)
	if err == nil && !seen {
		err = refuseBoardRank(boardrank.ErrMissingNeighbour)
	}
	return err
}

func ProbeEqualMove(ctx context.Context, q core.Queryer, call core.IssueWriteCall) error {
	move := call.Fields.Rank
	if move == nil {
		return nil
	}
	plan, err := boardrank.PlanMove(ctx, q, call.Writer.Caller, call.Key, move.After, move.Before)
	if err != nil || !plan.Equal {
		return nil
	}
	if seen, err := rankNeighboursSeen(ctx, q, call); err != nil || !seen {
		return err
	}
	return refuseBoardRank(boardrank.ProbeOlderRelease(ctx, q))
}

func PlanBoardMove(ctx context.Context, q core.Queryer, call core.IssueWriteCall) (boardrank.Plan, error) {
	move := call.Fields.Rank
	if move == nil {
		return boardrank.Plan{}, nil
	}
	plan, err := boardrank.PlanMove(ctx, q, call.Writer.Caller, call.Key, move.After, move.Before)
	if err == nil || errors.Is(err, boardrank.ErrUnordered) || errors.Is(err, boardrank.ErrSelfNeighbour) {
		if err := requireRankNeighboursSeen(ctx, q, call); err != nil {
			return plan, err
		}
	}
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
		event, err := s.QueueEvent(ledger, model.IssueUpdated.New(core.IssueOwner(key).Event(actor), actor, payload))
		if err != nil {
			return nil, err
		}
		appended = append(appended, event)
	}
	return appended, nil
}
