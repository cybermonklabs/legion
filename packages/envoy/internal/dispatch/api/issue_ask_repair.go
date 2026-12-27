package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/poolguard"
)

const IssueAskRepairInterval = 10 * time.Minute

const issueAskRepairTimeout = 5 * time.Minute

const IssueAskRepairLease = "issue-ask-repair"

type IssueAskRepair struct {
	Withdrawn int
	Restored  int
	// kept for one release: roll-window-attributes
	Swept        int
	LeftResolved int
}

func (r IssueAskRepair) Changed() bool {
	// kept for one release: roll-window-attributes
	if r.Swept > 0 {
		return true
	}
	return r.Withdrawn > 0 || r.Restored > 0 || r.LeftResolved > 0
}

func (r IssueAskRepair) LogArgs() []any {
	args := []any{"withdrawn", r.Withdrawn, "restored", r.Restored}
	// kept for one release: roll-window-attributes
	args = append(args, "swept", r.Swept)
	return append(args, "left_resolved", r.LeftResolved)
}

func (r *IssueAskRepair) add(other IssueAskRepair) {
	r.Withdrawn += other.Withdrawn
	r.Restored += other.Restored
	// kept for one release: roll-window-attributes
	r.Swept += other.Swept
	r.LeftResolved += other.LeftResolved
}

// RunIssueAskRepair repairs issue asks as the server's own work until ctx ends.
func RunIssueAskRepair(ctx context.Context, deps Deps, leases duty.Leases, retry time.Duration) {
	s := &server{deps: deps.systemWork()}
	var markedSince *time.Time
	var unrepaired []string
	pass := func(ctx context.Context) {
		markedSince, unrepaired = s.repairIssueAsksOnTick(ctx, markedSince, unrepaired)
	}
	for ctx.Err() == nil {
		if duty.Exclusive(ctx, nil, leases, IssueAskRepairLease, time.Time{}, 0, pass) {
			duty.RunLeased(ctx, leases, IssueAskRepairLease, IssueAskRepairInterval, duty.TickAfterInterval, pass)
			return
		}
		if clock.Real().Sleep(ctx, duty.Jittered(retry)) != nil {
			return
		}
	}
}

func (s *server) repairIssueAsksOnTick(ctx context.Context, markedSince *time.Time, retry []string) (*time.Time, []string) {
	passCtx, cancel := s.clock().WithTimeout(ctx, issueAskRepairTimeout)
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

const closedIssueHoldingOpenAsk = `i.closed_at is not null
	and exists (select 1 from asks a where a.issue_key = i.key and a.state = 'open')`

const openIssueHoldingWithdrawnAsk = `i.closed_at is null
	and exists (select 1 from asks a where a.issue_key = i.key and ` + restorableAsk + `)`

const issueAskRepairCandidates = `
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

const issueAsksOwed = `
	select (select count(*) from issues i where ` + closedIssueHoldingOpenAsk + `),
	       (select count(*) from issues i where ` + openIssueHoldingWithdrawnAsk + `)
`

func IssueAsksOwed(ctx context.Context, database *store.Store) (closedWithOpen, openWithWithdrawn int, err error) {
	if err = database.Pool.QueryRow(ctx, issueAsksOwed).Scan(&closedWithOpen, &openWithWithdrawn); err != nil {
		return 0, 0, fmt.Errorf("count the issues whose asks a repair would withdraw or restore: %w", err)
	}
	return closedWithOpen, openWithWithdrawn, nil
}

func (s *server) repairIssueAsks(ctx context.Context, markedSince *time.Time, retry []string) (IssueAskRepair, time.Time, []string, error) {
	var total IssueAskRepair
	var began time.Time
	if s.deps.Store == nil || s.deps.Store.Pool == nil {
		return total, began, nil, errors.New("repair issue asks: database unavailable")
	}
	ctx = poolguard.WithTransactionTracking(ctx)
	var issues []string
	if err := s.deps.Store.Pool.QueryRow(ctx, issueAskRepairCandidates, markedSince, retry).Scan(&began, &issues); err != nil {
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
		repair, err := s.repairIssueAsksOf(ctx, issueKey, nil)
		if err != nil {
			slog.Error("dispatch: repair the asks of an issue", "issue", issueKey, "error", docs.LoggedError(err))
			failures = append(failures, fmt.Errorf("%s: %w", issueKey, err))
			unrepaired = append(unrepaired, issueKey)
			continue
		}
		total.add(repair)
	}
	if len(failures) > 0 {
		return total, began, unrepaired, fmt.Errorf("repair the asks of %d of %d issues: %w", len(failures), len(issues), errors.Join(failures...))
	}
	return total, began, nil, nil
}

func (s *server) repairIssueAsksOf(ctx context.Context, issueKey string, opened *[]string) (IssueAskRepair, error) {
	var repair IssueAskRepair
	tx, err := s.begin(ctx)
	if err != nil {
		return repair, err
	}
	defer tx.Rollback(ctx)
	documentCtx, ledger := s.deps.Docs.Join(ctx, tx)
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
<<<<<<< 05a4f6ee
			count(*) filter (where `+restorableAsk+`)
		from asks a where a.issue_key = $1
	`, issueKey).Scan(&open, &withdrawn); err != nil {
		return repair, fmt.Errorf("read the issue's asks: %w", err)
	}
	if closed && open == 0 {
		var documents []string
		if err := tx.QueryRow(ctx, `
			select array(
				select d.id::text from artifacts d
||||||| d853902591c6066fe414bd7f2036c97f2a665487
			count(*) filter (where `+restorableAsk+`),
			exists (
				select 1 from artifacts d join doc_settlements_pending p on p.artifact_id = d.id
=======
			count(*) filter (where `+restorableAsk+`)
		from asks a where a.issue_key = $1
	`, issueKey).Scan(&open, &withdrawn); err != nil {
		return repair, fmt.Errorf("read the issue's asks: %w", err)
	}
	if err := store.AsOwnerIn(ctx, tx, store.OwnerMaintainsDocumentWork, func(q store.Queryer) error {
		return q.QueryRow(ctx, `
			select exists (
				select 1 from artifacts d join doc_settlements_pending p on p.artifact_id = d.id
>>>>>>> origin/legion/i19-e812
				where d.issue_key = $1 and d.kind = 'doc'
					and not exists (select 1 from artifact_deletions deletion where deletion.artifact_id = d.id and deletion.deleted_at is not null)
			)
<<<<<<< 05a4f6ee
		`, issueKey).Scan(&documents); err != nil {
			return repair, fmt.Errorf("read the issue's documents: %w", err)
		}
		if len(documents) > 0 {
			if err := store.AsOwnerIn(ctx, tx, store.OwnerMaintainsDocumentWork, func(markers store.Queryer) error {
				return markers.QueryRow(ctx, `
					select exists (select 1 from doc_settlements_pending where artifact_id = any($1::uuid[]))
				`, documents).Scan(&owesSettlement)
			}); err != nil {
				return repair, fmt.Errorf("read the issue's pending document settlements: %w", err)
			}
		}
||||||| d853902591c6066fe414bd7f2036c97f2a665487
		from asks a where a.issue_key = $1
	`, issueKey).Scan(&open, &withdrawn, &owesSettlement); err != nil {
		return repair, fmt.Errorf("read the issue's asks: %w", err)
=======
		`, issueKey).Scan(&owesSettlement)
	}); err != nil {
		return repair, fmt.Errorf("read whether the issue's documents owe a settlement: %w", err)
>>>>>>> origin/legion/i19-e812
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
			s.log().Warn("dispatch: leave the asks of a closed issue with no issue.closed event as they are",
				"issue", issueKey, "open_asks", open, "owes_settlement", owesSettlement)
			return repair, nil
		}
		openAsks, withdrawing, err := s.readOpenIssueAsks(documentCtx, tx, issueKey)
		if err != nil {
			return repair, err
		}
		unindexed, err := s.sweepIssueAskBlocksTx(documentCtx, tx, issueKey, nil, withdrawing, closer)
		if err != nil {
			return repair, err
		}
		// kept for one release: roll-window-attributes
		repair.Swept = len(unindexed)
		planned, err := planWithdrawal(documentCtx, tx, issueKey, openAsks, closer)
		if err != nil {
			return repair, err
		}
		var asks []model.Ask
		asks, events, err = s.recordWithdrawnAsksTx(ledger, issueKey, planned, closer)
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
			s.log().Warn("dispatch: leave the withdrawn asks of an open issue with no event reopening it as they are",
				"issue", issueKey, "withdrawn_asks", withdrawn)
			return repair, nil
		}
		restore, err := s.prepareRestoration(documentCtx, tx, issueKey, reopener)
		if err != nil {
			return repair, err
		}
		if events, err = s.recordRestoredAsksTx(documentCtx, tx, ledger, issueKey, restore, reopener); err != nil {
			return repair, err
		}
		repair.Restored = len(restore.restored)
		repair.LeftResolved = len(restore.leftResolved)
		if opened != nil {
			restored = scopedAskIDs(restore.restored)
		}
	default:
		return repair, nil
	}
	if err := ledger.Commit(ctx); err != nil {
		return IssueAskRepair{}, err
	}
	s.publish(ctx, appendedEvents(events...)...)
	if opened != nil {
		*opened = restored
	}
	if repair.Changed() {
		s.log().Info("dispatch: repaired the asks of an issue", append([]any{"issue", issueKey}, repair.LogArgs()...)...)
	}
	return repair, nil
}

type askRepairHookAnswer struct {
	Opened []string `json:"opened"`
}

func (s *server) repairIssueAsksHook(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	var opened []string
	if _, err := s.repairIssueAsksOf(r.Context(), r.PathValue("key"), &opened); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if opened == nil {
		opened = []string{}
	}
	WriteJSON(w, http.StatusOK, askRepairHookAnswer{Opened: opened})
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
