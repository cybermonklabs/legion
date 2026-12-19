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

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/poolguard"
)

// IssueAskRepairInterval is how often RunIssueAskRepair repairs the asks of closed and reopened
// issues after the boot's own pass. Old and new processes share one database during a roll, so a
// process older than the withdrawal can close an issue after this one's boot pass, leaving its
// asks open, or reopen one without restoring its withdrawn asks: each interval converges them.
const IssueAskRepairInterval = 10 * time.Minute

// issueAskRepairTimeout bounds one interval pass. Each issue commits on its own, so a pass cut
// short keeps what it repaired, and the next one goes on from what is left.
const issueAskRepairTimeout = 5 * time.Minute

// issueAskRepairLease names the lease one interval pass runs under. Two passes running at once
// are correct - they serialise on each issue's owner lock, and the second finds nothing left - but they
// would read the same documents for the same result, which is reason enough for one process to
// run it each interval.
const issueAskRepairLease = "issue-ask-repair"

// IssueAskRepair counts what one RepairIssueAsks pass changed: the asks it withdrew on closed
// issues, the asks it restored on reopened ones, the approval requests it left resolved there for
// the form of The Spec, and the readable ask blocks with no ask row its sweeps of closed issues'
// documents marked resolved, which only a sweep while another build serves marks.
type IssueAskRepair struct {
	Withdrawn int
	Restored  int
	// kept for one release: roll-window-attributes
	Swept int
	// LeftResolved counts the withdrawn approval requests a restore left resolved, because a text
	// of a document they name breaks the form of The Spec (prepareRestoration).
	LeftResolved int
}

// Changed reports whether the pass changed anything.
func (r IssueAskRepair) Changed() bool {
	// kept for one release: roll-window-attributes
	if r.Swept > 0 {
		return true
	}
	return r.Withdrawn > 0 || r.Restored > 0 || r.LeftResolved > 0
}

// LogArgs are the counts as slog key-value pairs.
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

// RepairIssueAsks repairs asks left in the wrong state by a build older than the withdrawal
// rule. Dispatch uses this code at boot and during a roll, rather than a data migration:
//   - a closed issue holding open asks gets them withdrawn exactly as a close withdraws them,
//     attributed to the actor of its latest issue.closed event, every field as the event stores
//     it, and its documents the close's final sweep below;
//   - an open issue holding withdrawn asks gets them restored exactly as a reopen restores them,
//     attributed to the actor of the event that reopened it last: the first issue.updated after its
//     latest issue.closed whose status is not done; a withdrawn ask of a document an earlier
//     build marked deleted, which a close by a release before this one can leave, is no such ask
//     (restorableAsk) and stays closed: no route of this build restores that document;
//   - a closed issue one of whose live documents owes a settlement marked after markedSince (any,
//     when it is nil) - a write a room stored after the close's sweep, before its process heard of
//     the close, or a room of a process of an older build, which never hears of it, leaves one -
//     gets the close's final sweep: its resolved block asks' blocks and copies, and its answered
//     block asks' copies, the answer left out, are written again from their rows, and every
//     readable ask block with no ask row and no source is marked resolved, each one logged,
//     attributed to its latest closer. The sweep's write arms the document's settlement, which
//     saves what the sweep wrote whether or not the issue is closed. A deleted document's pending
//     row is no reason to sweep: no settlement of it runs, and the sweep writes none of its blocks
//     (docs.issueDocumentIDs). The sweep (sweepIssueAskBlocksTx) writes block attributes only,
//     never an ask row or an ask event, and a document whose stored history does not load is
//     logged and left as it is (docs.Service.WriteIssueAskStates).
//
// A closed issue's repair writes each of its documents once, the withdrawn asks' blocks beside
// the sweep's, and counts every unindexed block it marks resolved as swept.
//
// An issue with no event naming the closer or the reopener is logged and left as it is: no actor
// is invented. Each repair runs in a transaction under the issue's owner lock, then rereads
// its state and asks (store.LockOwnerAndRead). It dates new records when it writes them.
// Concurrent repairs serialize on that lock. A pass with nothing to repair writes nothing.
// Each issue's transaction ends docs.WriteRequestBound after it begins (repairIssueAsksOf).
// A failed issue, one that reached that bound included, is logged and the pass continues; its
// error counts the failures.
// A restore uses the same form gate as a reopen (prepareRestoration). A withdrawn approval request
// whose covered document fails that gate stays resolved with the findings as its reason.
// Both runners use routes.AppContext.APIDeps, including the Spec roots from DISPATCH_SPEC_ROOTS.
func RepairIssueAsks(ctx context.Context, deps Deps, markedSince *time.Time) (IssueAskRepair, error) {
	s := &server{deps: deps}
	repair, _, _, err := s.repairIssueAsks(ctx, markedSince, nil)
	return repair, err
}

// RunIssueAskRepair runs RepairIssueAsks every IssueAskRepairInterval until ctx ends, each pass
// under issueAskRepairLease for one interval, so one process repairs per interval however many
// serve the database; leases is required, as it is of every leased loop. The ticks are
// duty.RunLeased's, a ticker's: the first one interval after the call, then one each interval;
// the first tick a pass overran comes at once with the moment it was due, and only the ones after
// it are dropped.
// This loop uses issueAskRepairTimeout for each pass and logs
// "dispatch: repaired the asks of closed and reopened issues" with withdrawn, restored, swept and
// left_resolved when a pass changed something. An error is logged and a later pass retries.
//
// The sweeps are bounded the same way. A closed issue's document settles as an open one's does,
// so it owes its settlement only until the resumption arms it
// (docs.Service.RunSettlementResumption), but one whose settlement fails every time keeps owing
// it, and a pass that swept every closed issue owing a settlement would read such documents each
// interval, for good. After its first pass, which sweeps them all, each pass sweeps only the
// documents marked owing since the last pass that listed its candidates began, less one interval,
// so a write whose transaction began before that pass and committed after it is still swept, and
// the issues that pass did not repair: each one whose repair failed and each one it did not reach
// before its time ran out. The window moves with every pass that listed its candidates, so one
// issue that fails every pass costs each pass that issue alone rather than a sweep of every closed
// issue owing a settlement; a pass that could not list them moves nothing and carries what the
// pass before it carried. The window and the carried issues live in this call, in the one process
// that runs it: when the lease moves, another process's pass starts from its own window and
// carried issues (no window on its first interval pass, so it sweeps every closed issue whose
// documents owe a settlement) and never sees these.
func RunIssueAskRepair(ctx context.Context, deps Deps, leases duty.Leases) {
	s := &server{deps: deps}
	var markedSince *time.Time
	var unrepaired []string
	duty.RunLeased(ctx, leases, issueAskRepairLease, IssueAskRepairInterval, duty.TickAfterInterval, func(ctx context.Context) {
		markedSince, unrepaired = s.repairIssueAsksOnTick(ctx, markedSince, unrepaired)
	})
}

// repairIssueAsksOnTick is one interval pass of RunIssueAskRepair, bounded by
// issueAskRepairTimeout, logging what it changed and why it failed. It sweeps the documents marked
// owing after markedSince (all, when it is nil) and the closed issues of retry, and answers the
// next pass's bound and retry: one interval before the pass began, by the database's clock, and
// the issues it did not repair; or markedSince and retry as they were, when it could not list its
// candidates.
func (s *server) repairIssueAsksOnTick(ctx context.Context, markedSince *time.Time, retry []string) (*time.Time, []string) {
	passCtx, cancel := s.clock().WithTimeout(ctx, issueAskRepairTimeout)
	defer cancel()
	repair, began, unrepaired, err := s.repairIssueAsks(passCtx, markedSince, retry)
	if repair.Changed() {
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

// closedIssueHoldingOpenAsk is the SQL predicate, on issues i, that holds for a closed issue one
// of whose asks is open: an issue whose asks RepairIssueAsks withdraws, as a close withdraws them.
const closedIssueHoldingOpenAsk = `i.closed_at is not null
	and exists (select 1 from asks a where a.issue_key = i.key and a.state = 'open')`

// openIssueHoldingWithdrawnAsk is the SQL predicate, on issues i, that holds for an open issue one
// of whose asks a close withdrew and whose document no delete marked (restorableAsk): an issue
// whose asks RepairIssueAsks restores, as a reopen restores them.
const openIssueHoldingWithdrawnAsk = `i.closed_at is null
	and exists (select 1 from asks a where a.issue_key = i.key and ` + restorableAsk + `)`

// issueAskRepairCandidates lists the issues a repair may have work on, read without locks: each
// is decided again under its row. The withdrawals and restorations come first, so a pass cut
// short by its time spends it on them rather than on the sweeps. A closed issue is swept when one
// of its documents owes a settlement marked after $1, or at all when $1 is null or the issue is
// one of $2, the issues the last pass did not repair. It also answers the database's clock as the
// list was read.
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

// issueAsksOwed counts the issues of each kind issueAskRepairCandidates lists for a withdrawal or
// a restoration, by the same predicates: the closed issues holding an open ask, then the open
// issues holding a withdrawn ask whose document no delete marked.
const issueAsksOwed = `
	select (select count(*) from issues i where ` + closedIssueHoldingOpenAsk + `),
	       (select count(*) from issues i where ` + openIssueHoldingWithdrawnAsk + `)
`

// IssueAsksOwed is the probe of whether RepairIssueAsks has an ask to withdraw or restore: it
// counts, in one statement on database.Pool, the closed issues holding an open ask, whose asks a
// repair withdraws, and the open issues holding a withdrawn ask whose document no delete marked,
// whose asks it restores. It is
// built from the predicates the repair's candidates are listed by (issueAskRepairCandidates), so
// it counts the issues the repair would withdraw or restore the asks of, and no other; the closed
// issues whose documents owe a settlement, which the repair sweeps, are not part of it.
// cmd/dispatch-seed's settle step asks it, so a seeded data set holds no issue a server's repair
// would act on, or would log and leave where no issue.closed event names its closer.
func IssueAsksOwed(ctx context.Context, database *store.Store) (closedWithOpen, openWithWithdrawn int, err error) {
	if err = database.Pool.QueryRow(ctx, issueAsksOwed).Scan(&closedWithOpen, &openWithWithdrawn); err != nil {
		return 0, 0, fmt.Errorf("count the issues whose asks a repair would withdraw or restore: %w", err)
	}
	return closedWithOpen, openWithWithdrawn, nil
}

// repairIssueAsks is RepairIssueAsks, sweeping only the closed issues whose documents were marked
// owing a settlement after markedSince, or every one when it is nil, and the closed issues of
// retry whose documents owe one at all. It answers when it began, by the database's clock, zero
// when it could not list its candidates, and the candidates it did not repair: each one whose
// repair failed and each one it did not reach before ctx ended.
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
			if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
				err = fmt.Errorf("the issue's write bound of %s ended its transaction, which rolled back, and the next pass repairs the issue: %w", s.issueAskWriteBound(), err)
			}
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

// repairIssueAsksOf repairs issueKey's asks (RepairIssueAsks) in a transaction of its own, which
// it commits through the document ledger before publishing the events it appended. Where opened is
// not nil, it receives, once the repair has committed, the ids of the asks its restore opened
// again, oldest first, which the ask repair's test hook answers (repairIssueAsksHook).
//
// The transaction ends docs.WriteRequestBound after it begins (issueAskWriteBound), inside the
// pass's own bound. The pass is the server's own work, which carries no caller's mark, so Join
// puts no bound on it (docs' boundCallerWrite), and a transaction waiting on a lock another writer
// holds - the issue's owner lock, or a lock of one of its documents - would hold its connection
// until the pass's own bound ended it, if the pass has one: 30 s at boot (cmd/dispatch), 5
// minutes for an interval pass (issueAskRepairTimeout), spending the time of every issue after it.
// It would hold no slot of the serving server's write limit: the pass runs on a server of its own
// (RepairIssueAsks, RunIssueAskRepair), whose limiter is its own. A transaction the bound ends
// rolls back, and the next pass repairs the issue (repairIssueAsks). The publish after the commit
// runs under the pass's context, which the transaction's bound does not end. The test hook runs it
// on the serving server under a caller's write request instead: there it holds a slot of that
// server's write limit, and Join and the owner lock end at the caller's write-request bound.
func (s *server) repairIssueAsksOf(ctx context.Context, issueKey string, opened *[]string) (IssueAskRepair, error) {
	var repair IssueAskRepair
	pass := ctx
	ctx, cancel := context.WithTimeout(ctx, s.issueAskWriteBound())
	defer cancel()
	tx, err := s.begin(ctx)
	if err != nil {
		return repair, err
	}
	defer tx.Rollback(ctx)
	// Every read and the document work run first, holding no transaction id; the asks' rows, their
	// events and the document writes are queued on the ledger and run as one batch at its commit,
	// in the order made (INFRA-636), as the close and the reopen this stands in for run them.
	documentCtx, ledger := s.deps.Docs.Join(ctx, tx)
	defer ledger.Discard()
	var closed, owesSettlement bool
	var open, withdrawn int
	// The issue's owner lock, then its read in a statement of its own (store.LockOwnerAndRead).
	if err := store.LockOwnerAndRead(ctx, tx, store.IssueOwner(issueKey), `
		select closed_at is not null from issues where key = $1
	`, []any{issueKey}, &closed); err != nil {
		return repair, fmt.Errorf("lock the issue: %w", err)
	}
	if err := tx.QueryRow(ctx, `
		select
			count(*) filter (where a.state = 'open'),
			count(*) filter (where `+restorableAsk+`),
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
			s.log().Warn("dispatch: leave the asks of a closed issue with no issue.closed event as they are",
				"issue", issueKey, "open_asks", open, "owes_settlement", owesSettlement)
			return repair, nil
		}
		// The open asks are withdrawn as a close withdraws them, and the documents get the close's
		// final sweep (sweepClosedIssueAsks) in the same write: the open asks' blocks and copies
		// written resolved, while their rows still read open, beside the resolved and answered block
		// asks' blocks and copies from their rows as they stand, and every unindexed block marked
		// resolved. Every document write comes before the first event, and each withdrawal is
		// planned after them, as a close plans it (planWithdrawal).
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
		// A withdrawn approval request whose text breaks the form of The Spec is left resolved,
		// as a reopen leaves it (prepareRestoration), and counted apart.
		restore, err := s.prepareRestoration(documentCtx, tx, issueKey, reopener)
		if err != nil {
			return repair, err
		}
		if events, err = s.recordRestoredAsksTx(documentCtx, ledger, issueKey, restore, reopener); err != nil {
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
	s.publish(pass, appendedEvents(events...)...)
	if opened != nil {
		*opened = restored
	}
	if repair.Changed() {
		s.log().Info("dispatch: repaired the asks of an issue", append([]any{"issue", issueKey}, repair.LogArgs()...)...)
	}
	return repair, nil
}

// issueAskWriteBound is how long a transaction of the server's own that writes an issue's asks -
// an issue's of the ask repair's pass (repairIssueAsksOf), and a closed issue's sweep
// (sweepClosedIssueAsksTx) - runs from its begin before it is ended (docs.WriteRequestBound;
// issueAskWriteLimit in a test).
func (s *server) issueAskWriteBound() time.Duration {
	if s.issueAskWriteLimit > 0 {
		return s.issueAskWriteLimit
	}
	return docs.WriteRequestBound
}

// askRepairHookAnswer is what the ask repair's test hook answers: the ids of the asks the repair
// opened again, oldest first, an empty list where it opened none.
type askRepairHookAnswer struct {
	Opened []string `json:"opened"`
}

// repairIssueAsksHook answers POST /api/v1/issues/{key}/_test/ask-repair: it runs the ask repair
// for the issue the path names (repairIssueAsksOf), as the boot's pass and each interval's pass
// run it for every candidate issue, and answers the asks it opened again. Test-only: mounted by
// routes() only when Deps.TestHooksEnabled is set, so a driver can hold the repair to its rules
// for an issue it set up, which no route starts otherwise (RunIssueAskRepair). It runs in this
// process alone: the repair reads and writes only the database, under the issue's owner lock.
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

// latestIssueEventActor reads the actor of the event query selects for issueKey, exactly as the
// event stores it, and whether there is one.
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
