package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/specform"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// withdrawnAsk is the SQL predicate, on asks a, that holds for an ask a close withdrew
// (model.AskResolutionWithdrawn).
const withdrawnAsk = `a.state = 'resolved' and a.resolution->>'kind' = '` + model.AskResolutionWithdrawn + `'`

// documentDeletedAsk is the SQL predicate, on asks a, that holds for an ask the delete of its
// document withdrew (model.AskResolutionDocumentDeleted), which the document's restore opens.
const documentDeletedAsk = `a.state = 'resolved' and a.resolution->>'kind' = '` + model.AskResolutionDocumentDeleted + `'`

// askOfLiveDocument is the SQL predicate, on asks a, that holds for an ask whose document is not
// deleted: the document of a block ask is the one holding its block (block_artifact_id), and that
// of an approval request the one it asks approval of (approval->>'artifact_id'), the two kinds of
// ask the delete of a document withdraws (withdrawDocumentAsks); every other ask holds it, an ask
// on a passage of a deleted document among them. The mark is the document's row of
// artifact_deletions, read alone: the row stands only beside the document's own.
const askOfLiveDocument = `not exists (
		select from artifact_deletions d
		where d.deleted_at is not null and d.artifact_id = coalesce(a.block_artifact_id,
			case when a.kind = 'approval' then (a.approval->>'artifact_id')::uuid end))`

// restorableAsk is the SQL predicate, on asks a, that holds for an ask a close withdrew whose
// document is not deleted: the asks the reopen restores (prepareRestoration) and the ask repair's
// restore finds (issueAskRepairCandidates, repairIssueAsksOf). An ask of a deleted document reads
// withdrawn only where a close by a release before this one left it so, since this build's delete
// writes document_deleted over a withdrawn ask (withdrawDocumentAsks): it stays closed, and the
// document's restore opens what its delete withdrew.
const restorableAsk = withdrawnAsk + ` and ` + askOfLiveDocument

// WithdrawnReason is the reason recorded on an ask the close of issueKey withdrew
// (planWithdrawal). cmd/dispatch-seed writes the same reason on an ask it places withdrawn on an
// issue it writes closed, so a seeded withdrawal reads as a close's.
func WithdrawnReason(issueKey string) string {
	return fmt.Sprintf("Withdrawn by the close of %s.", issueKey)
}

// deleteWithdrawnReason is the reason recorded on an ask the delete of the document named name
// withdrew (model.AskResolutionDocumentDeleted).
func deleteWithdrawnReason(name string) string {
	return fmt.Sprintf("Withdrawn by the delete of %s.", name)
}

// settleIssueBeforeClose runs, before a close of issueKey opens its transaction, the settlement
// each document of the issue owes, so every ask block written into them is an ask, credited to its
// author, for the close to withdraw with a record. The reason is the asks: a block credited after
// the withdrawal would be an open ask on a closed issue that nothing withdraws, so a settlement
// after the close credits none. It saves such a block resolved with no ask, and the block becomes
// an ask once the issue reopens. It holds no transaction or lock, so it cannot meet the close's. A
// settlement that stops short is run again a few times within a short budget
// (docs.SettleIssueDocuments): one that met updates the room had not stored yet, one a write
// superseded (another process's append among them, which the settlement catches its room up with
// first), and one whose room held a stored history that was replaced under it, which is reloaded
// at the head, each settle on a later attempt. A settlement still short after those is logged and
// the close proceeds; its blocks are not asks yet, and the close's sweep marks them resolved
// (sweepClosedIssueAsks). For an issue already closed, or none, this settles nothing first: its
// close is refused, and the resumption settles what a closed issue's documents owe
// (docs.Service.RunSettlementResumption).
//
// ctx must not end when the client goes away (outlivingTheClient): a settlement runs to its end
// whether or not the client waits for the close, as the settlement it stands in for would. On a
// keyed request it still ends at the keyed run's bound (keyedRunLimit). issueSettleBudget
// (docs.SettleIssueDocuments) bounds only the waits for the rooms' durable appends and whether a
// retry starts, not a settlement already running.
func (s *server) settleIssueBeforeClose(ctx context.Context, issueKey string) {
	if s.deps.Store == nil || s.deps.Store.Pool == nil {
		return
	}
	if _, open, err := issueStatus(ctx, issueKey, pooledOwnerRead(s.deps.Store.Pool)); err != nil || !open {
		return
	}
	if err := s.deps.Docs.SettleIssueDocuments(ctx, issueKey); err != nil {
		slog.Warn("dispatch: close an issue whose documents did not all settle first", "issue", issueKey, "error", docs.LoggedError(err))
	}
}

// The close withdraws every open ask of its issue and the reopen restores them, in two halves
// each, so their document work runs in the transaction's read phase, before its first write
// (INFRA-636). The first half (prepareWithdrawal, prepareRestoration) reads the asks and writes
// their blocks and copies into the issue's documents (docs.WriteIssueAskStates), whose writes queue
// on ctx's ledger, and the close's first half plans each ask's withdrawal too, since the plan
// reads the ask's row and node; the second (recordWithdrawnAsksTx, recordRestoredAsksTx) queues
// each ask's row write and event after them, so in the write phase every document write comes
// before the first ask event, as the close and the reopen order them. Each event's thread_logins
// is read by its own insert, after its ask's write (events.ThreadLoginsOf). The reopen's second
// half also does its follow of the versions a settlement wrote while the issue was closed, whose
// reads and renders are document work, so a reopen runs both halves in its read phase, one after
// the other.
//
// ctx is joined to tx (Docs.Join) and ledger is its ledger; the caller holds the issue's owner
// lock and has locked every event owner it appends to (LockOwners) before calling, and commits
// through the ledger and publishes the returned events once it has.

// prepareWithdrawal is the close's first half: it reads every open ask of issueKey and writes the
// blocks showing them in the issue's documents, and their copies, resolved, while the rows still
// read open (docs.WriteIssueAskStates classifies copies by the rows as they stand), and then plans
// each ask's withdrawal (planWithdrawal), all before the close's first write. Unindexed blocks are
// the close's final sweep's to mark (sweepClosedIssueAsks). It answers the withdrawal planned,
// oldest id first, for recordWithdrawnAsksTx.
func (s *server) prepareWithdrawal(ctx context.Context, tx pgx.Tx, issueKey string, actor model.Actor) (withdrawal, error) {
	open, shown, err := s.readOpenIssueAsks(ctx, tx, issueKey)
	if err != nil {
		return withdrawal{}, err
	}
	if _, err := s.deps.Docs.WriteIssueAskStates(ctx, issueKey, shown, actor, false); err != nil {
		return withdrawal{}, err
	}
	return planWithdrawal(ctx, tx, issueKey, open, actor)
}

// withdrawal is what a close planned of its issue's open asks, for recordWithdrawnAsksTx: the
// asks, oldest id first, as their withdrawal leaves them, each beside its scope, which its
// ask.resolved names (readIssueAsksWithScope); each one's withdrawal, planned through the one
// writer of an ask's answer state, by the ask's index; and what each withdrawal states on its
// ask's node, held for that ask's ask.resolved, by the same index.
type withdrawal struct {
	asks    []askWithScope
	settled []asks.Settled
	held    []graphstore.Uncaused
}

// planWithdrawal plans the withdrawal of each of open, the open asks of issueKey readOpenIssueAsks
// read with their scopes: resolved with kind withdrawn, naming actor, the closer
// (docs.PlanAskResolution, through the ledger joined to ctx, which records each plan as its ask's
// latest). It reads each ask's row and node and writes nothing, so its caller runs it in the
// transaction's read phase, before the close's first write gives the transaction its id;
// recordWithdrawnAsksTx queues what it planned.
func planWithdrawal(ctx context.Context, tx pgx.Tx, issueKey string, open []askWithScope, actor model.Actor) (withdrawal, error) {
	reason := WithdrawnReason(issueKey)
	planned := withdrawal{
		asks:    make([]askWithScope, len(open)),
		settled: make([]asks.Settled, len(open)),
		held:    make([]graphstore.Uncaused, len(open)),
	}
	for index, read := range open {
		settled, withdrawn, err := docs.PlanAskResolution(ctx, tx, read.ask, model.AskResolutionWithdrawn, reason, actor, time.Now(), &planned.held[index])
		if err != nil {
			return withdrawal{}, err
		}
		planned.asks[index], planned.settled[index] = askWithScope{ask: withdrawn, scope: read.scope}, settled
	}
	return planned, nil
}

// readOpenIssueAsks reads every open ask of issueKey, oldest id first, each beside its scope
// (readIssueAsksWithScope), in tx, which the caller holds the issue's owner lock in, and answers
// them beside the same asks as their blocks show them once withdrawn: resolved.
// WriteIssueAskStates writes nothing from a resolution. The rows are read plainly: every writer of
// an issue's asks takes the issue's owner lock first (store.LockOwner), so none moves them while
// the caller holds it.
func (s *server) readOpenIssueAsks(ctx context.Context, tx pgx.Tx, issueKey string) ([]askWithScope, []model.Ask, error) {
	open, err := s.readIssueAsksWithScope(ctx, tx, `
		where a.issue_key = $1 and a.state = 'open'
		order by a.id
	`, issueKey)
	if err != nil {
		return nil, nil, err
	}
	shown := make([]model.Ask, len(open))
	for index, read := range open {
		ask := read.ask
		ask.State = "resolved"
		shown[index] = ask
	}
	return open, shown, nil
}

// recordWithdrawnAsksTx is the close's second half: it queues each withdrawal planned, the asks
// of issueKey planWithdrawal planned resolved with kind withdrawn, and one ask.resolved event for
// each, whose actor is actor, the closer, and whose owner is the issue, and right after it the
// append of what that withdrawal stated on the ask's node, under that event. It reads nothing,
// so it runs after the close's first write. It answers the asks as withdrawn and the events,
// filled in once Commit has run the write phase.
func (s *server) recordWithdrawnAsksTx(ledger *docs.Ledger, issueKey string, planned withdrawal, actor model.Actor) ([]model.Ask, []*model.Event, error) {
	withdrawn := make([]model.Ask, len(planned.asks))
	appended := make([]*model.Event, 0, len(planned.asks))
	for index, resolved := range planned.asks {
		ask := resolved.ask
		withdrawn[index] = ask
		// The withdrawal goes through the one writer of an ask's answer state, planned in the
		// read phase (planWithdrawal) and queued here on the ledger; what it states on the ask's
		// node waits for the ask.resolved queued below.
		if err := ledger.Queue(planned.settled[index].Queue); err != nil {
			return nil, nil, err
		}
		event, err := s.queueLoggedEvent(ledger, issueOwner(issueKey).event(
			"ask.resolved", actor, model.NewAskEventPayload(ask, model.ReferenceChanges{}, resolved.scope),
		), events.ThreadLoginsOf(ask.ID), "", "")
		if err != nil {
			return nil, nil, err
		}
		// What the withdrawal stated on the ask's node learns the event the step before appended.
		held := planned.held[index]
		if err := ledger.Queue(func(b *store.WriteBatch) error {
			graphstore.QueueCaused(b, held, graphstore.LatestEvent)
			return nil
		}); err != nil {
			return nil, nil, err
		}
		appended = append(appended, event)
	}
	return withdrawn, appended, nil
}

// restoration is what a restore of withdrawn asks leaves for its events: the reopen's first half
// for its second (prepareRestoration, recordRestoredAsksTx), and a document's restore for its own
// (restoreDocumentAsks, queueRestoredAskEvents). It holds the asks it wrote back open and the
// approval requests it left resolved, each oldest id first and each beside its scope, which its
// event names (readIssueAsksWithScope); what each restore states on its ask's node, held for that
// ask's ask.opened, and what each resolution states on its request's node, held for that request's
// ask.resolved, each by the index of its ask among them; the versions the reopen follows
// (docs.Service.ClosedIssueVersions; none for a document's restore); and the time it restored the
// asks at, which the parts' index is written at too.
type restoration struct {
	restored         []askWithScope
	restoredHeld     []graphstore.Uncaused
	leftResolved     []askWithScope
	leftResolvedHeld []graphstore.Uncaused
	versions         []docs.ClosedIssueVersion
	at               time.Time
}

// prepareRestoration is the reopen's first half: it reads every ask of issueKey a close withdrew
// whose document is not deleted (restorableAsk), so an ask of a deleted document stays closed
// for its document's restore, and writes each back open, with no answer and no resolution,
// keeping everything else (an approval request its id, approval and hand-back, so its turn is the
// one it had), through the one writer of an ask's answer state, which takes the answer and the
// resolution off the ask's node and its row (docs.WriteRestoredAsks); then it writes the blocks
// showing them and their copies open, reading the rows as those writes leave them. It answers the
// restored asks, the approval requests it left resolved, what each restore and each resolution
// states on its ask's node, the versions it read and the time of its restore, for
// recordRestoredAsksTx.
//
// It also marks owing a settlement each document of the issue whose ask blocks a settlement after
// the reopen has to reconcile (docs.MarkReopenOwedAskDocuments), reading the rows as the restore
// leaves them, open: one that holds an ask block no settlement has indexed, which a settlement
// while the issue was closed saved resolved with no ask, recording its author; the block document
// of each open block ask, among them a restored ask whose block left that document while the
// issue was closed, which the ask-state write found no block of and so did not write; and one
// holding the block of an ask a settlement retracted, which came back while the issue was closed
// and stayed retracted. The settlement this mark leaves owed opens the first kind's ask, credited
// to its recorded author, retracts a restored ask whose block left, and restores the retracted
// ask. Its pending rows are queued after the ask-state write and before the first event, and no
// copy lock comes after them (docs.lockProjectCopies).
//
// An approval request has no block, so its own restore writes no document: the other asks are
// restored, written and marked first. It then reads the versions it follows for each document of
// the issue (docs.Service.ClosedIssueVersions), and judges each approval request
// (openRestoredRequests) by the form of The Spec (specFormOf, spec_form.go) at the versions it
// names once the follow has moved it (docs.FollowedDocuments), which are the versions it names
// when the reopen ends. A request with a covered document whose text breaks the form at those
// versions is not opened again: its resolution, with kind resolved and the findings as its reason
// (specform.ActRestore), naming actor, is queued through the one writer of an ask's answer state
// (docs.WriteAskResolution), and recordRestoredAsksTx queues its one ask.resolved event and then
// what the resolution states on the request's node, under that event. It has no block, so no
// document write changes, and the resolution takes it out of withdrawnAsk, so no later restore or
// repair finds it again. Its author reads the findings, which name the version that broke the
// form. The requests that pass are written back open after the judgment. Every restore of the two
// is made at one time, and each one's held write stays with its own ask, so the ask.opened that
// recordRestoredAsksTx queues for an ask is the cause of that ask's restore, whichever of the two
// wrote it.
func (s *server) prepareRestoration(ctx context.Context, tx pgx.Tx, issueKey string, actor model.Actor) (restoration, error) {
	withdrawn, err := s.readIssueAsksWithScope(ctx, tx, `
		where a.issue_key = $1 and `+restorableAsk+`
		order by a.id
	`, issueKey)
	if err != nil {
		return restoration{}, err
	}
	result := restoration{at: time.Now().UTC()}
	requests, others := splitRestoredAsks(withdrawn)
	// What each restore states on its ask's node waits for that ask's ask.opened, which
	// recordRestoredAsksTx queues.
	othersHeld := make([]graphstore.Uncaused, len(others))
	if err := docs.WriteRestoredAsks(ctx, tx, others, actor, result.at, othersHeld); err != nil {
		return restoration{}, err
	}
	if _, err := s.deps.Docs.WriteIssueAskStates(ctx, issueKey, others, actor, false); err != nil {
		return restoration{}, err
	}
	if err := s.deps.Docs.MarkReopenOwedAskDocuments(ctx, issueKey); err != nil {
		return restoration{}, err
	}
	if result.versions, err = s.deps.Docs.ClosedIssueVersions(ctx, issueKey); err != nil {
		return restoration{}, err
	}
	return s.openRestoredRequests(ctx, tx, result, withdrawn, requests, others, othersHeld, actor)
}

// reopenedAsk is ask as a restore writes it back open (docs.WriteRestoredAsks): open, with no
// answer and no resolution, and everything else as it was.
func reopenedAsk(ask model.Ask) model.Ask {
	ask.State = "open"
	ask.Answer = nil
	ask.Resolution = nil
	return ask
}

// splitRestoredAsks parts closed, the asks a restore opens again, each beside its scope, into the
// approval requests among them, as they stand, which the restore judges by the form of The Spec
// before it opens them (openRestoredRequests), and every other ask, written back open
// (reopenedAsk), each oldest id first as closed is.
func splitRestoredAsks(closed []askWithScope) (requests []askWithScope, others []model.Ask) {
	for _, read := range closed {
		if read.ask.Kind == "approval" && read.ask.Approval != nil {
			requests = append(requests, read)
			continue
		}
		others = append(others, reopenedAsk(read.ask))
	}
	return requests, others
}

// openRestoredRequests judges each of requests, the approval requests among closed that a restore
// opens again, by the form of The Spec at the versions it names once restore.versions are followed
// (docs.FollowedDocuments; none for a document's restore, which follows no version), and writes
// back open each that passes, in actor's name at restore.at (docs.WriteRestoredAsks). One whose
// covered document's text breaks the form is left resolved, with the findings as its reason
// (specform.ActRestore), naming actor. others are the rest of closed, which the restore wrote back
// open before it, and othersHeld what each of their restores states on its ask's node. It answers
// restore with closed as the restore leaves it, for the restore's events (queueRestoredAskEvents):
// the asks written back open, oldest id first, each beside its scope and what its restore states
// on its node, and the requests left resolved, each beside its scope and what its resolution
// states on its node.
func (s *server) openRestoredRequests(ctx context.Context, tx pgx.Tx, restore restoration, closed, requests []askWithScope, others []model.Ask, othersHeld []graphstore.Uncaused, actor model.Actor) (restoration, error) {
	left := map[string]bool{}
	opening := make([]model.Ask, 0, len(requests))
	for _, request := range requests {
		ask := request.ask
		form, err := s.deps.SpecForm.specFormOf(ctx, tx, docs.FollowedDocuments(ask.Approval.Documents, restore.versions), specform.ActRestore)
		if err != nil {
			return restoration{}, err
		}
		if refusal := form.refusal(specform.ActRestore); refusal != nil {
			// What the resolution states on the request's node waits for its ask.resolved, which
			// queueRestoredAskEvents queues.
			var held graphstore.Uncaused
			resolved, err := docs.WriteAskResolution(ctx, tx, ask, specFormRestoreResolution, refusal.Error(), actor, &held)
			if err != nil {
				return restoration{}, err
			}
			restore.leftResolved = append(restore.leftResolved, askWithScope{ask: resolved, scope: request.scope})
			restore.leftResolvedHeld = append(restore.leftResolvedHeld, held)
			left[ask.ID] = true
			continue
		}
		opening = append(opening, reopenedAsk(ask))
	}
	openingHeld := make([]graphstore.Uncaused, len(opening))
	if err := docs.WriteRestoredAsks(ctx, tx, opening, actor, restore.at, openingHeld); err != nil {
		return restoration{}, err
	}
	// The restored asks are answered oldest id first, as closed is, each beside the held write of
	// its own restore.
	held := make(map[string]graphstore.Uncaused, len(others)+len(opening))
	for index, ask := range others {
		held[ask.ID] = othersHeld[index]
	}
	for index, ask := range opening {
		held[ask.ID] = openingHeld[index]
	}
	restore.restored = make([]askWithScope, 0, len(closed)-len(left))
	restore.restoredHeld = make([]graphstore.Uncaused, 0, len(closed)-len(left))
	for _, read := range closed {
		if !left[read.ask.ID] {
			restore.restored = append(restore.restored, askWithScope{ask: reopenedAsk(read.ask), scope: read.scope})
			restore.restoredHeld = append(restore.restoredHeld, held[read.ask.ID])
		}
	}
	return restore, nil
}

// specFormRestoreResolution is the resolution kind of an approval request a restore leaves
// resolved for the form of The Spec: resolved, not withdrawn, so withdrawnAsk no longer holds for it.
const specFormRestoreResolution = "resolved"

// recordRestoredAsksTx is the reopen's second half: it indexes the parts of each of
// restore.restored, the asks prepareRestoration wrote back open, at the time of their restore,
// and queues one ask.opened event for each, whose actor is actor, the reopener, as settlement's
// own restoration of an ask appends, and right after it the append of what that ask's restore
// stated on its node, under that event. It then queues one ask.resolved event in actor's name for
// each of restore.leftResolved, the approval requests prepareRestoration left resolved, and right
// after it the append of what that request's resolution stated on its node, under that event.
//
// Once those events are queued, it does for each document of restore.versions what a settlement
// while the issue was closed skipped (docs.Service.FollowClosedIssueVersions): it moves the open
// approval request that names the document to that version, in the name of the editor a
// settlement while the issue was closed credited, and carries an approval to that version, as the
// version's own write does on an open issue. A document with updates its latest version does not
// hold, this reopen's ask-state write among them, is left to the settlement that saves them, whose
// version's own write does both. The move and the carry are queued after the ask.opened events and
// after the ask.resolved events of the requests left resolved, so a restored request reopens
// before it moves or a carry answers it, and a request left resolved is not moved, and they take
// no copy lock and write no pending row. It then forgets the editor a settlement while the issue
// was closed kept for each document that owes no settlement (doc_closed_edit_sources); a document
// that owes one keeps it until that settlement deletes it (docs.clearSettlementPending). The
// follow reads the requests and the asks' events and renders each version it carries over, so its
// caller runs this in the transaction's read phase; the events it appends reach the ledger, which
// publishes them as Commit ends, ahead of the ones this answers.
//
// It answers the ask.opened and ask.resolved events, filled in once Commit has run the write phase.
func (s *server) recordRestoredAsksTx(ctx context.Context, ledger *docs.Ledger, issueKey string, restore restoration, actor model.Actor) ([]*model.Event, error) {
	appended, err := s.queueRestoredAskEvents(ctx, ledger, issueOwner(issueKey), restore, actor)
	if err != nil {
		return nil, err
	}
	if err := s.deps.Docs.FollowClosedIssueVersions(ctx, issueKey, restore.versions); err != nil {
		return nil, err
	}
	return appended, nil
}

// queueRestoredAskEvents indexes the parts of each of restore.restored, the asks a restore wrote
// back open, at the time of their restore (restore.at), and queues one ask.opened event for each
// to eventOwner, whose actor is actor, as settlement's own restoration of an ask appends, and
// right after it the append of what that ask's restore stated on its node, under that event. It
// then queues one ask.resolved event in actor's name for each of restore.leftResolved, the
// approval requests it left resolved, and right after it the append of what that request's
// resolution stated on its node, under that event. The issue's reopen (recordRestoredAsksTx) and
// a document's restore (restoreDocumentAsks) queue them alike. It answers the events, filled in
// once Commit has run the write phase.
func (s *server) queueRestoredAskEvents(ctx context.Context, ledger *docs.Ledger, eventOwner owner, restore restoration, actor model.Actor) ([]*model.Event, error) {
	appended := make([]*model.Event, 0, len(restore.restored)+len(restore.leftResolved))
	for index, restored := range restore.restored {
		ask := restored.ask
		// The restore took each ask's answer off, which removes its answer part: the index is
		// queued after the row write that took it off (docs.WriteRestoredAsks), and the ask.opened
		// names what that moved and stamps the part rows the index leaves with its own id, so a
		// ?since= read lists them. The restore holds the parts alone, so their step reconciles
		// the question's references too (questionReconciled false).
		changes, err := s.queueAskParts(ctx, ledger, ask, nil, restore.at, false, model.ReferenceChanges{})
		if err != nil {
			return nil, err
		}
		event, err := s.queueLoggedEvent(ledger, eventOwner.event(
			"ask.opened", actor, model.NewAskEventPayload(ask, changes, restored.scope),
		), events.ThreadLoginsOf(ask.ID), "ask", ask.ID)
		if err != nil {
			return nil, err
		}
		// What the restore stated on the ask's node learns the ask.opened the step before
		// appended.
		held := restore.restoredHeld[index]
		if err := ledger.Queue(func(b *store.WriteBatch) error {
			graphstore.QueueCaused(b, held, graphstore.LatestEvent)
			return nil
		}); err != nil {
			return nil, err
		}
		appended = append(appended, event)
	}
	for index, resolved := range restore.leftResolved {
		ask := resolved.ask
		// Queued after the resolution's own write (openRestoredRequests), so its thread_logins are
		// read once the resolution is in, as every ask event's are.
		event, err := s.queueLoggedEvent(ledger, eventOwner.event(
			"ask.resolved", actor, model.NewAskEventPayload(ask, model.ReferenceChanges{}, resolved.scope),
		), events.ThreadLoginsOf(ask.ID), "", "")
		if err != nil {
			return nil, err
		}
		// What the resolution stated on the request's node learns the ask.resolved the step
		// before appended.
		held := restore.leftResolvedHeld[index]
		if err := ledger.Queue(func(b *store.WriteBatch) error {
			graphstore.QueueCaused(b, held, graphstore.LatestEvent)
			return nil
		}); err != nil {
			return nil, err
		}
		appended = append(appended, event)
	}
	return appended, nil
}

// documentAsksOf is the where clause, over askRowFrom, of the asks of the document $1 that its
// delete withdraws and its restore opens: its block asks (block_artifact_id) and its approval
// requests (approval->>'artifact_id'). The caller appends the state it reads and the order.
var documentAsksOf = `
		where (a.block_artifact_id = $1::uuid or (a.kind = 'approval' and a.approval->>'artifact_id' = $1::text))
			and `

// withdrawDocumentAsks is the delete's withdrawal of the asks of artifact, a document of an issue
// or of a project, by actor (deleteArtifactAs). It runs in the delete's read phase, in tx, which
// ctx is joined to and ledger is the ledger of, under the document owner's lock and its room's,
// before the delete writes its mark, so no ask transition's refusal of a deleted document's ask
// (transitionAskTx) meets it.
//
// Each open block ask of the document and each open approval request of it is resolved with the
// kind document_deleted (model.AskResolutionDocumentDeleted) and the reason deleteWithdrawnReason
// gives, naming actor, through the one writer of an ask's answer state (docs.WriteAskResolution),
// with one ask.resolved event each, to the document's owner (ownerForArtifact), the delete's own
// artifact.removed's, and right after it the append of what that resolution stated on the ask's
// node, under that event. An answered or resolved ask stays as it is, and so does an ask on a
// passage of the document, as a comment does. An ask the close of the document's issue withdrew
// becomes document_deleted with an ask.resolved event of its own, marked quiet
// (model.AskEventPayload.Quiet) and with thread_logins [] (the ask stayed closed, so it moves no
// Inbox row and nobody is told again that it closed: it wakes no route, claimant or author,
// reaches no follower, and the Legion daemon reads no close from it; the event keeps the ask
// shadow at every cut equal to the live read), so the issue's reopen leaves it closed
// (restorableAsk) and the document's restore opens it. The delete writes nothing into the
// document: its blocks keep showing each ask as it stood, for the restore.
//
// Another document of the owner that shows a copy of an open block ask withdrawn here owes its
// settlement, which the delete marks and arms once it commits (docs.SettleCopiesOfWithdrawn). That
// settlement finds the withdrawn ask no source (readCopiedAskSources), so the copy opens an ask
// of its own, which it keeps after the restore. Every ask's copies are marked in one call, before
// every resolution and every event, so every copy lock comes before the first pending row, and a
// project's copy lock comes after the room's lock the delete holds, the order a settlement takes
// them in. A copy the document holds of another
// document's ask is that document's, and nothing here touches it. It answers the events, filled in
// once Commit has run the write phase.
func (s *server) withdrawDocumentAsks(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, artifact model.Artifact, actor model.Actor) ([]*model.Event, error) {
	closing, err := s.readIssueAsksWithScope(ctx, tx, documentAsksOf+`(a.state = 'open' or `+withdrawnAsk+`)
		order by a.id
	`, artifact.ID)
	if err != nil {
		return nil, err
	}
	var copied []model.Ask
	for _, read := range closing {
		if read.ask.State == "open" && read.ask.BlockID != nil {
			copied = append(copied, read.ask)
		}
	}
	if err := s.deps.Docs.SettleCopiesOfWithdrawn(ctx, copied...); err != nil {
		return nil, err
	}
	reason := deleteWithdrawnReason(artifact.Name)
	appended := make([]*model.Event, 0, len(closing))
	for _, read := range closing {
		ask := read.ask
		// What the resolution states on the ask's node waits for its ask.resolved, queued below.
		var held graphstore.Uncaused
		withdrawn, err := docs.WriteAskResolution(ctx, tx, ask, model.AskResolutionDocumentDeleted, reason, actor, &held)
		if err != nil {
			return nil, err
		}
		payload := model.NewAskEventPayload(withdrawn, model.ReferenceChanges{}, read.scope)
		var logins *events.Logins
		if ask.State == "open" {
			logins = events.ThreadLoginsOf(withdrawn.ID)
		} else {
			// The ask stayed closed, so this rewrite tells nobody anything: it is quiet, so it wakes
			// nobody and reaches no follower (events.Quiet, the outbox's follower routes), and it
			// moves no Inbox row, so it names [] rather than leaving thread_logins absent (which the
			// web treats as an older server and refreshes every viewer's Replies for).
			payload.Quiet = true
			payload.ThreadLogins = []string{}
		}
		event, err := s.queueLoggedEvent(ledger, ownerForArtifact(artifact).event(
			"ask.resolved", actor, payload,
		), logins, "", "")
		if err != nil {
			return nil, err
		}
		// What the resolution stated on the ask's node learns the event the step before appended.
		if err := ledger.Queue(func(b *store.WriteBatch) error {
			graphstore.QueueCaused(b, held, graphstore.LatestEvent)
			return nil
		}); err != nil {
			return nil, err
		}
		appended = append(appended, event)
	}
	return appended, nil
}

// restoreDocumentAsks is the restore's half of the asks of artifact, the deleted document it
// restores, by actor (restoreArtifact): the asks its delete withdrew (document_deleted), read in
// tx, which ctx is joined to and ledger is the ledger of, under the document owner's lock and
// before the restore takes the room's lock, in the restore's read phase. Writing the document's
// blocks here (docs.Service.WriteDocumentAskStates) therefore joins the document's live write and
// flushes other processes' rooms before taking the writer slot and the document's advisory lock.
// No other ask changes.
//
// On an open issue, and for a project document, each opens as the issue's reopen opens an ask its
// close withdrew (prepareRestoration's statements): written back open with no answer and no
// resolution (docs.WriteRestoredAsks), its block written open in this document alone
// (docs.Service.WriteDocumentAskStates), an approval request judged by the form of The Spec first
// and left resolved where its text breaks it (openRestoredRequests), and one ask.opened each, or
// ask.resolved for a request left resolved, to the document's owner (queueRestoredAskEvents),
// each followed by what it stated on the ask's node, under that event. A version this opening
// leaves carries an approval as the reopen's does: where its only change from the approved text is
// in the asks' server-owned attributes (docs.attributeRemovalCase). On a closed issue
// each becomes withdrawn, as the close leaves an ask, with the close's reason, through the one
// writer of an ask's answer state (docs.WriteAskResolution), its block written resolved as the
// close's sweep writes it, and one ask.resolved event each, marked quiet and carrying
// thread_logins [] (it notifies no one and moves no Inbox row, as the delete's rewrite of a
// closed ask does, while keeping the ask shadow at every cut equal to the live read), and right
// after it the append of what that withdrawal stated on the ask's node, under that event, so the
// issue's reopen opens it (restorableAsk). It answers the events, filled in once Commit has run
// the write phase.
func (s *server) restoreDocumentAsks(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, artifact model.Artifact, open bool, actor model.Actor) ([]*model.Event, error) {
	withdrawn, err := s.readIssueAsksWithScope(ctx, tx, documentAsksOf+documentDeletedAsk+`
		order by a.id
	`, artifact.ID)
	if err != nil || len(withdrawn) == 0 {
		return nil, err
	}
	if !open {
		reason := WithdrawnReason(*artifact.IssueKey)
		closed := make([]model.Ask, 0, len(withdrawn))
		// What each withdrawal states on its ask's node waits for that ask's ask.resolved, queued
		// below.
		closedHeld := make([]graphstore.Uncaused, len(withdrawn))
		for index, read := range withdrawn {
			ask, err := docs.WriteAskResolution(ctx, tx, read.ask, model.AskResolutionWithdrawn, reason, actor, &closedHeld[index])
			if err != nil {
				return nil, err
			}
			closed = append(closed, ask)
		}
		if err := s.deps.Docs.WriteDocumentAskStates(ctx, artifact.ID, closed, actor); err != nil {
			return nil, err
		}
		eventOwner := ownerForArtifact(artifact)
		appended := make([]*model.Event, 0, len(closed))
		for index, ask := range closed {
			payload := model.NewAskEventPayload(ask, model.ReferenceChanges{}, withdrawn[index].scope)
			// The ask stayed closed, so this rewrite tells nobody anything and moves no Inbox row,
			// as the delete's does (withdrawDocumentAsks).
			payload.Quiet = true
			payload.ThreadLogins = []string{}
			event, err := s.queueEvent(ledger, eventOwner.event("ask.resolved", actor, payload))
			if err != nil {
				return nil, err
			}
			// What the withdrawal stated on the ask's node learns the event the step before
			// appended.
			held := closedHeld[index]
			if err := ledger.Queue(func(b *store.WriteBatch) error {
				graphstore.QueueCaused(b, held, graphstore.LatestEvent)
				return nil
			}); err != nil {
				return nil, err
			}
			appended = append(appended, event)
		}
		return appended, nil
	}
	restore := restoration{at: time.Now().UTC()}
	requests, others := splitRestoredAsks(withdrawn)
	// What each restore states on its ask's node waits for that ask's ask.opened, which
	// queueRestoredAskEvents queues.
	othersHeld := make([]graphstore.Uncaused, len(others))
	if err := docs.WriteRestoredAsks(ctx, tx, others, actor, restore.at, othersHeld); err != nil {
		return nil, err
	}
	if err := s.deps.Docs.WriteDocumentAskStates(ctx, artifact.ID, others, actor); err != nil {
		return nil, err
	}
	restore, err = s.openRestoredRequests(ctx, tx, restore, withdrawn, requests, others, othersHeld, actor)
	if err != nil {
		return nil, err
	}
	return s.queueRestoredAskEvents(ctx, ledger, ownerForArtifact(artifact), restore, actor)
}

// sweepClosedIssueAsks is the close's last pass over its issue's documents, run once the close
// has committed. The commit's notification (migration 20261101181500's trigger) closes the issue's
// rooms on every process, so a room stops taking a browser's ask block within moments of it; the
// sweep catches the blocks written before then. In a transaction of its own, holding the issue's
// owner lock and each of the issue's documents' writer slot and room from before that transaction
// begins (beginAskStatesWrite), it writes the blocks of withdrawn - the asks the close withdrew -
// and of every other resolved block ask of the issue, and their copies, again, from their rows as
// they now stand, writes the copies of every answered block ask of the issue from its row with the
// answer left out (docs.WriteIssueAskStates), and writes resolved every readable ask block no
// settlement has indexed: one a browser wrote into the room after the close forked it, or one
// whose settlement failed before the close. Each such block is logged. An issue reopened in the
// meantime is left alone. The sweep never fails the close: an error is logged. A block a room
// stores after the sweep, before its process has heard of the close, leaves its document owing a
// settlement, which runs on the closed issue: it saves the block resolved and opens no ask for
// it. The repair's interval pass sweeps a closed issue's document that still owes a settlement
// when it runs (RunIssueAskRepair).
//
// ctx must not end when the client goes away (outlivingTheClient), and no transaction is open.
func (s *server) sweepClosedIssueAsks(ctx context.Context, issueKey string, withdrawn []model.Ask, actor model.Actor) {
	if err := s.sweepClosedIssueAsksTx(ctx, issueKey, withdrawn, actor); err != nil {
		s.log().Error("dispatch: sweep the ask blocks of a closed issue", "issue", issueKey, "error", docs.LoggedError(err))
	}
}

// sweepClosedIssueAsksTx is the sweep's transaction, made again until it answers anything but a
// lock it could not take without waiting. It runs after the close has committed, on a context
// that outlives the client, outside the request's replay, so a busy legacy owner row of its own
// (store.BusyOf) is waited for here, with no transaction open, and the sweep is made again from
// its preparation (store.RetryHeld); the lock of a root's list of terms is waited for as every
// prepared document write waits for it (withPreparedWrite).
func (s *server) sweepClosedIssueAsksTx(ctx context.Context, issueKey string, withdrawn []model.Ask, actor model.Actor) error {
	pool, err := s.readyPool()
	if err != nil {
		return err
	}
	_, err = store.RetryHeld(ctx, pool, func() (struct{}, error) {
		return struct{}{}, s.withPreparedWrite(ctx, s.issueDocuments(ctx, issueKey), func(ctx context.Context) error {
			return s.sweepClosedIssueAsksPrepared(ctx, issueKey, withdrawn, actor)
		})
	})
	return err
}

// issueDocuments is the documents a write of issueKey's ask states writes (docs.IssueDocuments),
// read on the pool before the write's transaction, so that its first attempt finds each of them
// prepared (docs.WithPrepared) rather than finding them under the owner's lock, rolling back and
// taking the lock again. A read that fails prepares none: the write's own read under the owner's
// lock decides which documents it writes, and prepares those it finds.
func (s *server) issueDocuments(ctx context.Context, issueKey string) []string {
	pool, err := s.readyPool()
	if err != nil {
		return nil
	}
	documents, err := docs.IssueDocuments(ctx, pool, issueKey)
	if err != nil {
		return nil
	}
	return documents
}

// askStatesHoldAttempts is how many times beginAskStatesWrite reads and holds an issue's documents
// before it answers a hold that moved each time.
const askStatesHoldAttempts = 3

// askStatesHolder reads the hold of a transaction that writes an issue's ask states into its
// documents (askStatesHold, repairHold): its steps, and the reservations of the documents' writer
// slots those steps take, nil for none. A read the hold is made from that fails answers its error,
// and no transaction begins: the transaction is never begun without the hold it needs.
type askStatesHolder func(ctx context.Context, issueKey string) ([]store.HoldStep, *docs.LiveWriteReservations, error)

// beginAskStatesWrite begins the transaction of a write of issueKey's ask states into the issue's
// documents (docs.WriteIssueAskStates), holding before it begins the locks the hold reads, the ones
// that transaction takes first, in the order it takes them, so the transaction waits for no owner
// and no room. It answers the transaction and the documents' reservations, which the caller
// carries on ctx for the write's document operations (docs.LiveWriteReservations.Context) and
// whose Release - of every slot no write took - it defers. A hold whose check finds what it was
// read from moved (store.ErrHoldStale) is read and taken again, at most askStatesHoldAttempts
// times in all; past that it answers that error, as it answers a read of the hold that fails.
func (s *server) beginAskStatesWrite(ctx context.Context, issueKey string, hold askStatesHolder) (pgx.Tx, *docs.LiveWriteReservations, error) {
	for attempt := 1; ; attempt++ {
		steps, reserved, err := hold(ctx, issueKey)
		if err != nil {
			return nil, nil, err
		}
		tx, err := s.beginHolding(ctx, steps...)
		if err == nil {
			return tx, reserved, nil
		}
		reserved.Release()
		if attempt == askStatesHoldAttempts || !errors.Is(err, store.ErrHoldStale) {
			return nil, nil, err
		}
	}
}

// askStatesHold is the hold of a write of issueKey's ask states (docs.WriteIssueAskStates), in the
// order its transaction takes its locks: the issue's owner lock, then for each of the issue's
// documents, in the order the write writes them (docs.IssueDocuments), the flush of the other
// processes' rooms of it, its writer slot and its room's lock (docs.LiveWriteReservations). The
// write writes those documents alone, a copy of an ask among them: it reads a copy's source row
// and writes the copy's block in the issue's document that holds it. The documents are read on
// the pool, and again on the held connection once the owner is held: every write that creates,
// retires or removes a document of the issue holds its owner, so that read is the one the write's
// own read under the lock makes, and a list that moved since the first answers store.ErrHoldStale.
// An issue with no documents, or none at all, holds the owner alone, and the transaction answers
// it as it does with no hold. A document whose room is reloading or failed, or which the service
// is shutting down, refuses the hold with the refusal the write of it meets in that state
// (docs.LiveWriteReservations.Steps), which the begin answers before anything begins.
func (s *server) askStatesHold(ctx context.Context, issueKey string) ([]store.HoldStep, *docs.LiveWriteReservations, error) {
	pool, err := s.readyPool()
	if err != nil {
		return nil, nil, err
	}
	documents, err := docs.IssueDocuments(ctx, pool, issueKey)
	if err != nil {
		return nil, nil, fmt.Errorf("read the documents of %s before its transaction: %w", issueKey, err)
	}
	steps := []store.HoldStep{issueOwner(issueKey).hold().Then(func(ctx context.Context, q store.Queryer) error {
		held, err := docs.IssueDocuments(ctx, q, issueKey)
		if err != nil {
			return err
		}
		if !slices.Equal(held, documents) {
			return fmt.Errorf("%w: the documents of %s are %v, and were %v", store.ErrHoldStale, issueKey, held, documents)
		}
		return nil
	})}
	reserved := s.deps.Docs.ReserveLiveWrites(documents)
	held, err := reserved.Steps(ctx)
	if err != nil {
		reserved.Release()
		return nil, nil, err
	}
	return append(steps, held...), reserved, nil
}

// repairHold is the hold of a repair of issueKey's asks (repairIssueAsksPrepared), whose
// transaction writes every document of the issue (sweepIssueAskBlocksTx) only where the issue is
// closed: askStatesHold where the pool reads the issue closed, and the issue's owner alone where it
// reads it open, whose restoration takes its documents' locks inside its transaction, as one with
// no hold does. Once the owner is held the issue's closed state is read again on the held
// connection - a close and a reopen each hold the issue's owner - and one that moved since the
// pool's read answers store.ErrHoldStale. An issue the pool finds no row of holds the owner alone,
// and the transaction's own read answers it as it does with no hold.
func (s *server) repairHold(ctx context.Context, issueKey string) ([]store.HoldStep, *docs.LiveWriteReservations, error) {
	pool, err := s.readyPool()
	if err != nil {
		return nil, nil, err
	}
	owner := issueOwner(issueKey).hold()
	var closed bool
	switch err := pool.QueryRow(ctx, issueClosedRead, issueKey).Scan(&closed); {
	case errors.Is(err, pgx.ErrNoRows):
		return []store.HoldStep{owner}, nil, nil
	case err != nil:
		return nil, nil, fmt.Errorf("read whether %s is closed before its transaction: %w", issueKey, err)
	}
	asRead := func(ctx context.Context, q store.Queryer) error {
		var held bool
		if err := q.QueryRow(ctx, issueClosedRead, issueKey).Scan(&held); err != nil {
			return err
		}
		if held != closed {
			return fmt.Errorf("%w: %s's closed state is %t, and was %t", store.ErrHoldStale, issueKey, held, closed)
		}
		return nil
	}
	if !closed {
		return []store.HoldStep{owner.Then(asRead)}, nil, nil
	}
	steps, reserved, err := s.askStatesHold(ctx, issueKey)
	if err != nil {
		return nil, nil, err
	}
	return slices.Insert(steps, 1, store.HoldKeys().Then(asRead)), reserved, nil
}

func (s *server) sweepClosedIssueAsksPrepared(ctx context.Context, issueKey string, withdrawn []model.Ask, actor model.Actor) error {
	tx, reserved, err := s.beginAskStatesWrite(ctx, issueKey, s.askStatesHold)
	if err != nil {
		return err
	}
	defer reserved.Release()
	defer tx.Rollback(ctx)
	documentCtx, ledger := s.deps.Docs.Join(reserved.Context(ctx), tx)
	defer ledger.Discard()
	var closed bool
	// The issue's owner lock, then its read in a statement of its own (store.LockOwnerAndRead). The
	// sweep's document writes are queued for its commit: it writes nothing else.
	if err := store.LockOwnerAndRead(ctx, tx, store.IssueOwner(issueKey), `
		select closed_at is not null from issues where key = $1
	`, []any{issueKey}, &closed); err != nil {
		return fmt.Errorf("lock the closed issue: %w", err)
	}
	if !closed {
		return nil
	}
	ids := make([]string, len(withdrawn))
	for index, ask := range withdrawn {
		ids[index] = ask.ID
	}
	if _, err := s.sweepIssueAskBlocksTx(documentCtx, tx, issueKey, ids, nil, actor); err != nil {
		return err
	}
	return ledger.Commit(ctx)
}

// sweepIssueAskBlocksTx is the close's final sweep of issueKey's documents (sweepClosedIssueAsks)
// in tx, which the caller holds the issue's owner lock in and ctx is joined to: it writes the blocks of
// the asks withdrawnIDs names, the asks the close withdrew (none when nil), and of every other
// resolved or answered block ask of the issue, and their copies, from their rows as they stand,
// and the blocks of withdrawing, open asks as their blocks show them once withdrawn
// (readOpenIssueAsks), which a repair records withdrawn after this, all in one write of each
// document (docs.WriteIssueAskStates). It marks resolved every readable ask block no settlement
// has indexed, which WriteIssueAskStates logs, and answers them for a caller that counts them.
func (s *server) sweepIssueAskBlocksTx(ctx context.Context, tx pgx.Tx, issueKey string, withdrawnIDs []string, withdrawing []model.Ask, actor model.Actor) ([]docs.BlockRef, error) {
	// The rows as they stand under the issue's owner lock: a reopen, an answer and a second close
	// between the close's commit and this lock leave them other than the close wrote them. Every
	// other resolved or answered block ask's blocks are written from its row too: an ask resolved
	// or answered after the close's settlement ran and before its transaction took the issue's lock
	// marked its copies owed a settlement, which runs only after the close has committed, so the
	// sweep writes those copies its state now, in the one write it makes of each document. An
	// answered ask's own block is the answer route's to write, and WriteIssueAskStates leaves it as
	// it is. A nil withdrawnIDs is a null array, which matches no id. withdrawing are open rows,
	// which the query does not select.
	current, err := s.readIssueAsks(ctx, tx, `
		where a.issue_key = $1 and (a.id = any($2::uuid[]) or (a.state in ('resolved', 'answered') and a.block_id is not null))
		order by a.id
	`, issueKey, withdrawnIDs)
	if err != nil {
		return nil, err
	}
	marked, err := s.deps.Docs.WriteIssueAskStates(ctx, issueKey, append(current, withdrawing...), actor, true)
	if err != nil {
		return nil, err
	}
	// The blocks it hands back are the ones it marked resolved, which only a write while another
	// build serves marks.
	// kept for one release: roll-window-attributes
	return marked, nil
}

// askWithScope is one ask a read of an issue's asks read (readIssueAsksWithScope) beside its
// scope (askScopeColumn), which every ask.* event of it names: "" for an ask on no document.
type askWithScope struct {
	ask   model.Ask
	scope string
}

// scopedAskIDs is the ids of asks, in their order.
func scopedAskIDs(asks []askWithScope) []string {
	ids := make([]string, len(asks))
	for index, read := range asks {
		ids[index] = read.ask.ID
	}
	return ids
}

// readIssueAsks reads the asks (askRowColumns from askRowFrom) that where, a where clause over
// asks aliased a with its order, selects, with their opening event ids, as the ask.* event payloads
// carry them.
func (s *server) readIssueAsks(ctx context.Context, tx pgx.Tx, where string, args ...any) ([]model.Ask, error) {
	rows, err := tx.Query(ctx, `select `+askRowColumns+` `+askRowFrom+where, args...)
	if err != nil {
		return nil, fmt.Errorf("read the issue's asks: %w", err)
	}
	asks, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.Ask, error) {
		return scanAskRow(row)
	})
	if err != nil {
		return nil, fmt.Errorf("read the issue's asks: %w", err)
	}
	pointers := make([]*model.Ask, len(asks))
	for index := range asks {
		pointers[index] = &asks[index]
	}
	if err := s.attachOpenedEventIDs(ctx, tx, pointers); err != nil {
		return nil, err
	}
	return asks, nil
}

// readIssueAsksWithScope is readIssueAsks with each ask's scope beside it, read in the same
// statement (askScopeColumn off askScopeJoin).
func (s *server) readIssueAsksWithScope(ctx context.Context, tx pgx.Tx, where string, args ...any) ([]askWithScope, error) {
	rows, err := tx.Query(ctx, `select `+askRowColumns+`, `+askScopeColumn+` `+askRowFrom+askScopeJoin+where, args...)
	if err != nil {
		return nil, fmt.Errorf("read the issue's asks: %w", err)
	}
	read, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (askWithScope, error) {
		var scope *string
		ask, err := scanAskRow(row, &scope)
		return askWithScope{ask: ask, scope: deref(scope)}, err
	})
	if err != nil {
		return nil, fmt.Errorf("read the issue's asks: %w", err)
	}
	pointers := make([]*model.Ask, len(read))
	for index := range read {
		pointers[index] = &read[index].ask
	}
	if err := s.attachOpenedEventIDs(ctx, tx, pointers); err != nil {
		return nil, err
	}
	return read, nil
}
