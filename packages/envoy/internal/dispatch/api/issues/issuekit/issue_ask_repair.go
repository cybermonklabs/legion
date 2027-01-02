package issuekit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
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

// AskRepairLast is the last step of the transaction that repairs the asks of an issue. It gets the asks that the repair
// restored and the events that it appended, and an error of it stores nothing.
type AskRepairLast func(tx pgx.Tx, restored []string, appended []model.Event) error

// RepairIssueAsksOf withdraws the open asks of a closed issue, or restores the withdrawn ones of an open issue. A repair
// that changes something takes last, where it is not nil, just before its commit.
func (s *Server) RepairIssueAsksOf(ctx context.Context, issueKey string, last AskRepairLast) (IssueAskRepair, error) {
	return docs.UnderTransactionSchema(ctx, func(ctx context.Context) (repair IssueAskRepair, err error) {
		var fenced pgx.Tx
		var lock store.OwnerLock
		var closed bool
		err = s.Deps.Store.Pool.InBackground(ctx, store.BackgroundStep{
			Name: "issue-ask-repair", Subject: issueKey,
			Opening: func(ctx context.Context, tx pgx.Tx, _ int) (err error) {
				fenced = docs.FenceTransactionSchema(ctx, tx)
				lock, err = store.HoldOwnerAndRead(ctx, fenced, store.IssueOwner(issueKey), `
					select closed_at is not null from issues where key = $1
				`, []any{issueKey}, &closed)
				if err != nil {
					return fmt.Errorf("lock the issue: %w", err)
				}
				return docs.ClaimIssueDocuments(ctx, fenced, issueKey)
			},
			Work: func(ctx context.Context, _ pgx.Tx) (err error) {
				defer fenced.Rollback(ctx)
				repair, err = s.repairIssueAsksTx(ctx, fenced, lock, issueKey, closed, last)
				return err
			},
		})
		return repair, err
	})
}

func (s *Server) repairIssueAsksTx(
	ctx context.Context, tx pgx.Tx, lock store.OwnerLock, issueKey string, closed bool, last AskRepairLast,
) (IssueAskRepair, error) {
	var repair IssueAskRepair
	documentCtx, ledger := s.Deps.Docs.Join(ctx, tx)
	defer ledger.Discard()
	var open, withdrawn int
	var owing []string
	if err := tx.QueryRow(ctx, `
		select
			count(*) filter (where a.row_open),
			count(*) filter (where a.restorable),
			array(
				select d.id::text from artifacts d join doc_settlements_pending p on p.artifact_id = d.id
				where d.issue_key = $1 and d.kind = 'doc'
					and not exists (select 1 from artifact_deletions deletion where deletion.artifact_id = d.id and deletion.deleted_at is not null)
				order by d.id
			)
		from `+askrows.Unchecked(askrows.IssueKey, askrows.RowOpen, askrows.Restorable)+` a where a.issue_key = $1
	`, issueKey).Scan(&open, &withdrawn, &owing); err != nil {
		return repair, fmt.Errorf("read the issue's asks: %w", err)
	}
	var events []*model.Event
	var restored []string
	switch {
	case closed && open > 0:
		closer, found, err := latestIssueEventActor(ctx, tx, `
			select actor from events where issue_key = $1 and type = 'issue.closed' order by seq desc limit 1
		`, issueKey)
		if err != nil {
			return repair, fmt.Errorf("read the issue's closer: %w", err)
		}
		if !found {
			s.Log().Warn("dispatch: leave the asks of a closed issue with no issue.closed event as they are",
				"issue", issueKey, "open_asks", open, "owes_settlement", len(owing) > 0)
			return repair, nil
		}
		ended, err := s.AskReads().In(tx).EndedUnchecked(documentCtx, issueKey)
		if err != nil {
			return repair, err
		}
		withdrawal, err := conversationkit.Of(s.Server).AskUses().PrepareLateWithdrawal(documentCtx, ledger, lock, issueKey, closer, ended)
		if err != nil {
			return repair, err
		}
		if events, err = withdrawal.Write(documentCtx, ledger); err != nil {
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
		restoration, err := conversationkit.Of(s.Server).AskUses().RestoreOfIssue(documentCtx, tx, ledger, lock, issueKey, reopener)
		if err != nil {
			return repair, err
		}
		events, restored = restoration.Events, restoration.Restored
		repair.Restored, repair.LeftResolved = len(restored), len(restoration.LeftResolved)
	case closed:
		for _, document := range owing {
			s.Deps.Docs.ScheduleSettlement(document)
		}
		return repair, nil
	default:
		return repair, nil
	}
	if err := ledger.CommitReading(ctx, func(_ context.Context, tx pgx.Tx, appended []model.Event) error {
		if last == nil {
			return nil
		}
		return last(tx, restored, slices.Concat(appended, core.AppendedEvents(events...)))
	}); err != nil {
		return IssueAskRepair{}, err
	}
	s.PublishAt(ctx, ledger.CommittedAt(), core.AppendedEvents(events...)...)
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
