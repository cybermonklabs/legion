package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/jackc/pgx/v5"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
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

func lockIssueToRepair(ctx context.Context, tx pgx.Tx, issueKey string, closed *bool) (store.OwnerLock, error) {
	lock, err := store.HoldOwnerAndRead(ctx, tx, store.IssueOwner(issueKey), `
		select closed_at is not null from issues where key = $1
	`, []any{issueKey}, closed)
	if err != nil {
		return lock, fmt.Errorf("lock the issue: %w", err)
	}
	return lock, docs.ClaimIssueDocuments(ctx, tx, issueKey)
}

func (s *Server) RepairIssueAsksInBackground(ctx context.Context, issueKey string) (IssueAskRepair, error) {
	return docs.UnderTransactionSchema(ctx, func(ctx context.Context) (repair IssueAskRepair, err error) {
		var fenced pgx.Tx
		var lock store.OwnerLock
		var closed bool
		err = s.Deps.Store.Pool.InBackground(ctx, store.BackgroundStep{
			Name: "issue-ask-repair", Subject: issueKey, Hold: -1,
			Opening: func(ctx context.Context, tx pgx.Tx, _ int) (err error) {
				fenced = docs.FenceTransactionSchema(ctx, tx)
				lock, err = lockIssueToRepair(ctx, fenced, issueKey, &closed)
				return err
			},
			Work: func(ctx context.Context, _ pgx.Tx) (err error) {
				defer fenced.Rollback(ctx)
				repair, err = s.repairIssueAsksTx(ctx, fenced, lock, issueKey, closed, nil)
				return err
			},
		})
		return repair, err
	})
}

func (s *Server) RepairIssueAsksOf(ctx context.Context, issueKey string, opened *[]string) (IssueAskRepair, error) {
	return docs.UnderTransactionSchema(ctx, func(ctx context.Context) (IssueAskRepair, error) {
		return s.repairIssueAsksUnderSchema(ctx, issueKey, opened)
	})
}

func (s *Server) repairIssueAsksUnderSchema(ctx context.Context, issueKey string, opened *[]string) (IssueAskRepair, error) {
	var lock store.OwnerLock
	var closed bool
	tx, err := s.BeginInTurn(ctx, func(ctx context.Context, tx pgx.Tx) (err error) {
		lock, err = lockIssueToRepair(ctx, tx, issueKey, &closed)
		return err
	})
	if err != nil {
		return IssueAskRepair{}, err
	}
	defer tx.Rollback(ctx)
	return s.repairIssueAsksTx(ctx, tx, lock, issueKey, closed, opened)
}

func (s *Server) repairIssueAsksTx(ctx context.Context, tx pgx.Tx, lock store.OwnerLock, issueKey string, closed bool, opened *[]string) (IssueAskRepair, error) {
	var repair IssueAskRepair
	documentCtx, ledger := s.Deps.Docs.Join(ctx, tx)
	defer ledger.Discard()
	var owesSettlement bool
	var open, withdrawn int
	if err := tx.QueryRow(ctx, `
		select
			count(*) filter (where a.row_open),
			count(*) filter (where a.restorable),
			exists (
				select 1 from artifacts d join doc_settlements_pending p on p.artifact_id = d.id
				where d.issue_key = $1 and d.kind = 'doc'
					and not exists (select 1 from artifact_deletions deletion where deletion.artifact_id = d.id and deletion.deleted_at is not null)
			)
		from `+askrows.Unchecked(askrows.IssueKey, askrows.RowOpen, askrows.Restorable)+` a where a.issue_key = $1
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
		ended, err := s.AskReads().In(tx).EndedUnchecked(documentCtx, issueKey, nil)
		if err != nil {
			return repair, err
		}
		withdrawal, err := s.AskUses().PrepareLateWithdrawal(documentCtx, ledger, lock, issueKey, closer, ended)
		if err != nil {
			return repair, err
		}
		if _, events, err = withdrawal.Write(documentCtx, ledger); err != nil {
			return repair, err
		}
		repair.Withdrawn = len(events)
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
		restoration, err := s.AskUses().RestoreOfIssue(documentCtx, tx, ledger, lock, issueKey, reopener)
		if err != nil {
			return repair, err
		}
		events, restored = restoration.Events, restoration.Restored
		repair.Restored, repair.LeftResolved = len(restored), len(restoration.LeftResolved)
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
