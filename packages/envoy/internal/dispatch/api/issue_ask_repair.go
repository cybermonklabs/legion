package api

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/poolguard"
)

const IssueAskRepairInterval = 10 * time.Minute

const issueAskRepairTimeout = 5 * time.Minute

const IssueAskRepairLease = "issue-ask-repair"

func RunIssueAskRepair(ctx context.Context, deps core.Deps, leases duty.Leases, retry, interval time.Duration) {
	interval = cmp.Or(interval, IssueAskRepairInterval)
	s := &server{Server: &core.Server{Deps: deps}}
	var markedSince *time.Time
	var unrepaired []string
	pass := func(ctx context.Context) {
		markedSince, unrepaired = s.repairIssueAsksOnTick(ctx, markedSince, unrepaired)
	}
	for ctx.Err() == nil {
		if duty.Exclusive(ctx, nil, leases, IssueAskRepairLease, time.Time{}, 0, pass) {
			duty.RunLeased(ctx, leases, IssueAskRepairLease, interval, duty.TickAfterInterval, pass)
			return
		}
		if clock.Real().Sleep(ctx, duty.Jittered(retry)) != nil {
			return
		}
	}
}

func (s *server) repairIssueAsksOnTick(ctx context.Context, markedSince *time.Time, retry []string) (*time.Time, []string) {
	passCtx, cancel := s.Clock().WithTimeout(ctx, issueAskRepairTimeout)
	defer cancel()
	repair, began, unrepaired, err := s.repairIssueAsks(passCtx, markedSince, retry)
	if repair.Changed() || (markedSince == nil && err == nil) {
		slog.Info("dispatch: repaired the asks of closed and reopened issues", repair.LogArgs()...)
	}
	if err != nil && ctx.Err() == nil {
		slog.Error("dispatch: repair the asks of closed and reopened issues", append(repair.LogArgs(), "error", docs.LoggedFault(err))...)
	}
	if began.IsZero() {
		return markedSince, retry
	}
	since := began.Add(-IssueAskRepairInterval)
	return &since, unrepaired
}

var closedIssueHoldingOpenAsk = `i.closed_at is not null
	and exists (select 1 from ` + askrows.Unchecked(askrows.IssueKey, askrows.RowOpen) + ` a where a.issue_key = i.key and a.row_open)`

var openIssueHoldingWithdrawnAsk = `i.closed_at is null
	and exists (select 1 from ` + askrows.Unchecked(askrows.IssueKey, askrows.Restorable) + ` a where a.issue_key = i.key and a.restorable)`

var issueAskRepairCandidates = `
	select statement_timestamp(), array(
		select key from (
			select i.key, 0 as pass from issues i
			where ` + closedIssueHoldingOpenAsk + `
			union all
			select i.key, 0 from issues i
			where ` + openIssueHoldingWithdrawnAsk + `
			union all
			select i.key, 1 from issues i
			where i.closed_at is not null
				and exists (
					select 1 from artifacts d join doc_settlements_pending p on p.artifact_id = d.id
					where d.issue_key = i.key and d.kind = 'doc'
						and not exists (select 1 from artifact_deletions deletion where deletion.artifact_id = d.id and deletion.deleted_at is not null)
						and ($1::timestamptz is null or p.marked_at > $1 or i.key = any($2::text[]))
				)
		) candidates
		group by key
		order by min(pass), key
	)
`

var issueAsksOwed = `
	select (select count(*) from issues i where ` + closedIssueHoldingOpenAsk + `),
	       (select count(*) from issues i where ` + openIssueHoldingWithdrawnAsk + `)
`

func IssueAsksOwed(ctx context.Context, database *store.Store) (closedWithOpen, openWithWithdrawn int, err error) {
	if err = database.Pool.QueryRow(ctx, issueAsksOwed).Scan(&closedWithOpen, &openWithWithdrawn); err != nil {
		return 0, 0, fmt.Errorf("count the issues whose asks a repair would withdraw or restore: %w", err)
	}
	return closedWithOpen, openWithWithdrawn, nil
}

func (s *server) repairIssueAsks(ctx context.Context, markedSince *time.Time, retry []string) (core.IssueAskRepair, time.Time, []string, error) {
	var total core.IssueAskRepair
	var began time.Time
	if s.Deps.Store == nil || s.Deps.Store.Pool == nil {
		return total, began, nil, errors.New("repair issue asks: database unavailable")
	}
	ctx = poolguard.WithTransactionTracking(ctx)
	var issues []string
	if err := s.Deps.Store.Pool.QueryRow(ctx, issueAskRepairCandidates, markedSince, retry).Scan(&began, &issues); err != nil {
		return total, time.Time{}, nil, fmt.Errorf("list the issues whose asks need repair: %w", err)
	}
	var failures []error
	var unrepaired []string
	for index, issueKey := range issues {
		if ctx.Err() != nil {
			failures = append(failures, ctx.Err())
			unrepaired = append(unrepaired, issues[index:]...)
			break
		}
		repair, err := s.repairIssueAsksInBackground(ctx, issueKey)
		if err != nil {
			slog.Error("dispatch: repair the asks of an issue", "issue", issueKey, "error", docs.LoggedError(err))
			failures = append(failures, fmt.Errorf("%s: %w", issueKey, err))
			unrepaired = append(unrepaired, issueKey)
			continue
		}
		total.Add(repair)
	}
	if len(failures) > 0 {
		return total, began, unrepaired, fmt.Errorf("repair the asks of %d of %d issues: %w", len(failures), len(issues), errors.Join(failures...))
	}
	return total, began, nil, nil
}

func lockIssueToRepair(ctx context.Context, tx pgx.Tx, issueKey string, closed *bool) (store.OwnerLock, error) {
	lock, err := store.HoldOwnerAndRead(ctx, tx, store.IssueOwner(issueKey), `
		select closed_at is not null from issues where key = $1
	`, []any{issueKey}, closed)
	if err != nil {
		return lock, fmt.Errorf("lock the issue: %w", err)
	}
	return lock, nil
}

func (s *server) repairIssueAsksInBackground(ctx context.Context, issueKey string) (core.IssueAskRepair, error) {
	var repair core.IssueAskRepair
	var lock store.OwnerLock
	var closed bool
	err := s.Deps.Store.Pool.InBackground(ctx, store.BackgroundStep{
		Name: "issue-ask-repair", Subject: issueKey, Hold: -1,
		Opening: func(ctx context.Context, tx pgx.Tx, _ int) (err error) {
			lock, err = lockIssueToRepair(ctx, tx, issueKey, &closed)
			return err
		},
		Work: func(ctx context.Context, tx pgx.Tx) (err error) {
			defer tx.Rollback(ctx)
			repair, err = s.repairIssueAsksTx(ctx, tx, lock, issueKey, closed, nil)
			return err
		},
	})
	return repair, err
}

func (s *server) repairIssueAsksOf(ctx context.Context, issueKey string, opened *[]string) (core.IssueAskRepair, error) {
	var lock store.OwnerLock
	var closed bool
	tx, err := s.BeginInTurn(ctx, func(ctx context.Context, tx pgx.Tx) (err error) {
		lock, err = lockIssueToRepair(ctx, tx, issueKey, &closed)
		return err
	})
	if err != nil {
		return core.IssueAskRepair{}, err
	}
	defer tx.Rollback(ctx)
	return s.repairIssueAsksTx(ctx, tx, lock, issueKey, closed, opened)
}

func (s *server) repairIssueAsksTx(ctx context.Context, tx pgx.Tx, lock store.OwnerLock, issueKey string, closed bool, opened *[]string) (core.IssueAskRepair, error) {
	var repair core.IssueAskRepair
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
		return core.IssueAskRepair{}, err
	}
	s.Publish(ctx, core.AppendedEvents(events...)...)
	if opened != nil {
		*opened = restored
	}
	if repair.Changed() {
		s.Log().Info("dispatch: repaired the asks of an issue", append([]any{"issue", issueKey}, repair.LogArgs()...)...)
	}
	return repair, nil
}

type askRepairHookAnswer struct {
	Opened []string `json:"opened"`
}

func (s *server) repairIssueAsksHook(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	if err := s.RefuseMissingIssueOnPool(r.Context(), key); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	var opened []string
	if _, err := s.repairIssueAsksOf(r.Context(), key, &opened); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if opened == nil {
		opened = []string{}
	}
	core.WriteJSON(w, http.StatusOK, askRepairHookAnswer{Opened: opened})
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
