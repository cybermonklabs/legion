package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type IssueAskRepair struct {
	Withdrawn    int
	Restored     int
	LeftResolved int
}

func (r IssueAskRepair) Changed() bool {
	return r.Withdrawn > 0 || r.Restored > 0 || r.LeftResolved > 0
}

func (r IssueAskRepair) LogArgs() []any {
	return []any{"withdrawn", r.Withdrawn, "restored", r.Restored, "left_resolved", r.LeftResolved}
}

func (r *IssueAskRepair) Add(other IssueAskRepair) {
	r.Withdrawn += other.Withdrawn
	r.Restored += other.Restored
	r.LeftResolved += other.LeftResolved
}

func (s *Server) RepairIssueAsksOf(ctx context.Context, issueKey string, opened *[]string) (IssueAskRepair, error) {
	var repair IssueAskRepair
	tx, err := s.Begin(ctx)
	if err != nil {
		return repair, err
	}
	defer tx.Rollback(ctx)
	documentCtx, ledger := s.Deps.Docs.Join(ctx, tx)
	defer ledger.Discard()
	var closed, owesSettlement bool
	var open, withdrawn int
	if err := store.LockOwnerAndRead(ctx, tx, store.IssueOwner(issueKey), `
		select closed_at is not null from issues where key = $1
	`, []any{issueKey}, &closed); err != nil {
		return repair, fmt.Errorf("lock the issue: %w", err)
	}
	if err := tx.QueryRow(ctx, `
		select
			count(*) filter (where a.state = 'open'),
			count(*) filter (where `+RestorableAsk+`),
			exists (
				select 1 from artifacts d join doc_settlements_pending p on p.artifact_id = d.id
				where d.issue_key = $1 and d.kind = 'doc'
					and not exists (select 1 from artifact_deletions deletion where deletion.artifact_id = d.id and deletion.deleted_at is not null)
			)
		from asks a where a.issue_key = $1
	`, issueKey).Scan(&open, &withdrawn, &owesSettlement); err != nil {
		return repair, fmt.Errorf("read the issue's asks: %w", err)
	}
	var events []*model.Event
	var restored []string
	switch {
	case closed && (open > 0 || owesSettlement):
		closer, found, err := latestIssueEventActor(ctx, tx, `
			select actor from events where issue_key = $1 and type = 'issue.closed' order by seq desc limit 1
		`, issueKey)
		if err != nil {
			return repair, fmt.Errorf("read the issue's closer: %w", err)
		}
		if !found {
			s.Log().Warn("dispatch: leave the asks of a closed issue with no issue.closed event as they are",
				"issue", issueKey, "open_asks", open, "owes_settlement", owesSettlement)
			return repair, nil
		}
		openAsks, withdrawing, err := s.ReadOpenIssueAsks(documentCtx, tx, issueKey)
		if err != nil {
			return repair, err
		}
		if err := s.SweepIssueAskBlocksTx(documentCtx, tx, issueKey, nil, withdrawing, closer); err != nil {
			return repair, err
		}
		planned, err := PlanWithdrawal(documentCtx, tx, issueKey, openAsks, closer)
		if err != nil {
			return repair, err
		}
		var asks []model.Ask
		asks, events, err = s.RecordWithdrawnAsksTx(ledger, issueKey, planned, closer)
		if err != nil {
			return repair, err
		}
		repair.Withdrawn = len(asks)
	case !closed && withdrawn > 0:
		reopener, found, err := latestIssueEventActor(ctx, tx, `
			select e.actor from events e
			where e.issue_key = $1 and e.type = 'issue.updated' and e.payload->>'status' is distinct from 'done'
				and e.seq > (select max(c.seq) from events c where c.issue_key = $1 and c.type = 'issue.closed')
			order by e.seq limit 1
		`, issueKey)
		if err != nil {
			return repair, fmt.Errorf("read the issue's reopener: %w", err)
		}
		if !found {
			s.Log().Warn("dispatch: leave the withdrawn asks of an open issue with no event reopening it as they are",
				"issue", issueKey, "withdrawn_asks", withdrawn)
			return repair, nil
		}
		restore, err := s.PrepareRestoration(documentCtx, tx, issueKey, reopener)
		if err != nil {
			return repair, err
		}
		if events, err = s.RecordRestoredAsksTx(documentCtx, tx, ledger, issueKey, restore, reopener); err != nil {
			return repair, err
		}
		repair.Restored = len(restore.Restored)
		repair.LeftResolved = len(restore.LeftResolved)
		if opened != nil {
			restored = ScopedAskIDs(restore.Restored)
		}
	default:
		return repair, nil
	}
	if err := ledger.Commit(ctx); err != nil {
		return IssueAskRepair{}, err
	}
	s.Publish(ctx, AppendedEvents(events...)...)
	if opened != nil {
		*opened = restored
	}
	if repair.Changed() {
		s.Log().Info("dispatch: repaired the asks of an issue", append([]any{"issue", issueKey}, repair.LogArgs()...)...)
	}
	return repair, nil
}

func latestIssueEventActor(ctx context.Context, tx pgx.Tx, query, issueKey string) (model.Actor, bool, error) {
	var raw []byte
	if err := tx.QueryRow(ctx, query, issueKey).Scan(&raw); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return model.Actor{}, false, nil
		}
		return model.Actor{}, false, err
	}
	var actor model.Actor
	if err := json.Unmarshal(raw, &actor); err != nil {
		return model.Actor{}, false, fmt.Errorf("decode the event's actor: %w", err)
	}
	return actor, true, nil
}
