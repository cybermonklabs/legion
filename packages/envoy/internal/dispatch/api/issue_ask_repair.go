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

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/poolguard"
)

// IssueAskRepairInterval is how often RunIssueAskRepair repairs the asks of closed and reopened
// issues after its first pass. An older process can still close or reopen an issue without
// withdrawing or restoring its asks during a roll; each interval converges them.
const IssueAskRepairInterval = 10 * time.Minute

// issueAskRepairTimeout bounds one interval pass. Each issue commits on its own, so a pass cut
// short keeps what it repaired, and the next one goes on from what is left.
const issueAskRepairTimeout = 5 * time.Minute

// IssueAskRepairLease names the lease shared by the startup and interval passes. Concurrent
// passes would serialise on each issue's owner lock and read the same documents for no gain.
const IssueAskRepairLease = "issue-ask-repair"

// IssueAskRepair counts what one repair pass changed: the asks it withdrew on closed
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

// RunIssueAskRepair tries a full leased pass at startup, without a period record: a process that
// starts after a peer has already served this period still needs its first full sweep. A peer may
// die holding the lease mid-pass, so a skipped startup attempt retries until it gets a turn or
// ctx ends. Then duty.RunLeased runs one pass per IssueAskRepairInterval across the processes.
// A failed or timed-out pass is logged, and the next pass repairs what it left. Dispatch repairs
// these asks in this code, at startup and during a roll, rather than in a data migration.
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
// that runs it. Every process starts without either and runs its own full sweep before it joins
// duty.RunLeased, so a replacement rediscovers older work a stopped process left behind.
func RunIssueAskRepair(ctx context.Context, deps Deps, leases duty.Leases, retry time.Duration) {
	s := &server{deps: deps}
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

// repairIssueAsksOnTick is one interval pass of RunIssueAskRepair, bounded by
// issueAskRepairTimeout, logging what it changed ("dispatch: repaired the asks of closed and
// reopened issues", with withdrawn, restored, swept and left_resolved) and why it failed. It sweeps the documents marked
// owing after markedSince (all, when it is nil) and the closed issues of retry, and answers the
// next pass's bound and retry: one interval before the pass began, by the database's clock, and
// the issues it did not repair; or markedSince and retry as they were, when it could not list its
// candidates.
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

// closedIssueHoldingOpenAsk is the SQL predicate, on issues i, that holds for a closed issue one
// of whose asks is open: an issue whose asks the repair (repairIssueAsks) withdraws, as a close
// withdraws them.
const closedIssueHoldingOpenAsk = `i.closed_at is not null
	and exists (select 1 from asks a where a.issue_key = i.key and a.state = 'open')`

// openIssueHoldingWithdrawnAsk is the SQL predicate, on issues i, that holds for an open issue one
// of whose asks a close withdrew and whose document no delete marked (restorableAsk): an issue
// whose asks the repair restores, as a reopen restores them.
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

// IssueAsksOwed is the probe of whether the ask repair (RunIssueAskRepair) has an ask to withdraw
// or restore: it counts, in one statement on database.Pool, the closed issues holding an open ask,
// whose asks a repair withdraws, and the open issues holding a withdrawn ask whose document no
// delete marked, whose asks it restores. It is built from the predicates the repair's candidates
// are listed by (issueAskRepairCandidates), so it counts the issues the repair would withdraw or
// restore the asks of, and no other; the closed issues whose documents owe a settlement, which the
// repair sweeps, are not part of it. cmd/dispatch-seed's settle step asks it, so a seeded data set
// holds no issue a server's repair would act on, or would log and leave where no issue.closed
// event names its closer.
func IssueAsksOwed(ctx context.Context, database *store.Store) (closedWithOpen, openWithWithdrawn int, err error) {
	if err = database.Pool.QueryRow(ctx, issueAsksOwed).Scan(&closedWithOpen, &openWithWithdrawn); err != nil {
		return 0, 0, fmt.Errorf("count the issues whose asks a repair would withdraw or restore: %w", err)
	}
	return closedWithOpen, openWithWithdrawn, nil
}

// repairIssueAsks brings each issue's asks to the state its last close or reopen calls for.
// A closed issue's open asks are withdrawn as its latest closer. An open issue's withdrawn asks
// are restored as its latest reopener; a withdrawn ask of a document an earlier build marked
// deleted, which a close by a release before this one can leave, is no such ask (restorableAsk)
// and stays closed: no route of this build restores that document. An issue with no event naming
// that actor is logged and left as it is. A restore checks the form of an approval request as a
// reopen does (prepareRestoration), using the routes' own dependencies, including the roots of
// The Spec from DISPATCH_SPEC_ROOTS; a withdrawn approval request whose covered document fails
// that form stays resolved with the findings as its reason.
//
// It also sweeps closed issues whose live documents were marked owing a settlement after
// markedSince (all when nil), or whose keys are in retry and still owe a settlement. A late write
// by a room can leave that mark even after the close's sweep. A deleted document's pending row is
// no reason to sweep: no settlement of it runs, and the sweep writes none of its blocks
// (docs.issueDocumentIDs). The sweep restates resolved asks' blocks and copies and answered asks'
// copies from their rows, and marks readable ask blocks with no ask row or source resolved. Each
// document is written once, and its settlement saves the changes. The sweep
// (sweepIssueAskBlocksTx) writes block attributes only, never an ask row or an ask event. A
// document outside the Proof schema, or one whose stored history does not load, is logged and left
// as it is (docs.Service.WriteIssueAskStates); any other document error, such as an element this
// build cannot read (docs.ErrDocNewerContent), fails the issue's repair, which is logged and tried
// again by this process's next pass.
//
// Each issue commits under its own owner lock, reading the issue and its asks again under that
// lock (store.LockOwnerAndRead). A pass that changes nothing appends no events. A failed issue is logged and does not stop
// the pass. The pass returns when it began on the database's clock (zero if it could not list
// its candidates), every candidate it could not repair or did not reach, and the error.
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

// repairIssueAsksOf repairs issueKey's asks and sweeps its documents (RepairIssueAsks) in a
// transaction of its own, which it commits through the document ledger before publishing the
// events it appended. The issue's documents, which its withdrawal, sweep or restoration writes,
// are prepared before it (issueDocuments), and the locks of a closed issue's sweep - the owner's,
// then each document's writer slot and room - are held before it begins (repairHold).
//
// Its restoration can carry an approval, as a reopen does (recordRestoredAsksTx), so it runs under
// withPreparedWrite: the lock of a root's list of terms is only tried inside the transaction, and a
// held one is waited for with no transaction open. Where opened is not nil, it receives, once the
// repair has committed, the ids of the asks its restore opened again, oldest first, which the ask
// repair's test hook answers (repairIssueAsksHook).
func (s *server) repairIssueAsksOf(ctx context.Context, issueKey string, opened *[]string) (IssueAskRepair, error) {
	var repaired IssueAskRepair
	err := s.withPreparedWrite(ctx, s.issueDocuments(ctx, issueKey), func(ctx context.Context) error {
		var err error
		repaired, err = s.repairIssueAsksPrepared(ctx, issueKey, opened)
		return err
	})
	return repaired, err
}

func (s *server) repairIssueAsksPrepared(ctx context.Context, issueKey string, opened *[]string) (IssueAskRepair, error) {
	var repair IssueAskRepair
	tx, reserved, err := s.beginAskStatesWrite(ctx, issueKey, s.repairHold)
	if err != nil {
		return repair, err
	}
	defer reserved.Release()
	defer tx.Rollback(ctx)
	// Every read and the document work run first, holding no transaction id; the asks' rows, their
	// events and the document writes are queued on the ledger and run as one batch at its commit,
	// in the order made (INFRA-636), as the close and the reopen this stands in for run them.
	documentCtx, ledger := s.deps.Docs.Join(reserved.Context(ctx), tx)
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
	s.publish(ctx, appendedEvents(events...)...)
	if opened != nil {
		*opened = restored
	}
	if repair.Changed() {
		s.log().Info("dispatch: repaired the asks of an issue", append([]any{"issue", issueKey}, repair.LogArgs()...)...)
	}
	return repair, nil
}

// askRepairHookAnswer is what the ask repair's test hook answers: the ids of the asks the repair
// opened again, oldest first, an empty list where it opened none.
type askRepairHookAnswer struct {
	Opened []string `json:"opened"`
}

// repairIssueAsksHook answers POST /api/v1/issues/{key}/_test/ask-repair: it runs the ask repair
// for the issue the path names (repairIssueAsksOf), as the startup pass and each interval's pass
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
