package api

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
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
// on a passage of a deleted document among them.
const askOfLiveDocument = `not exists (
		select from artifacts d
		where d.deleted_at is not null and d.id = coalesce(a.block_artifact_id,
			case when a.kind = 'approval' then (a.approval->>'artifact_id')::uuid end))`

// restorableAsk is the SQL predicate, on asks a, that holds for an ask a close withdrew whose
// document is not deleted: the asks the reopen restores (prepareRestoration) and the ask repair's
// restore finds (issueAskRepairCandidates, repairIssueAsksOf). An ask of a deleted document reads
// withdrawn only where a close by a release before this one left it so, since this build's delete
// writes document_deleted over a withdrawn ask (withdrawDocumentAsks): it stays closed, and the
// document's restore opens what its delete withdrew.
const restorableAsk = withdrawnAsk + ` and ` + askOfLiveDocument

// withdrawnReason is the reason recorded on an ask the close of issueKey withdrew.
func withdrawnReason(issueKey string) string {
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
		slog.Warn("dispatch: close an issue whose documents did not all settle first", "issue", issueKey, "error", err)
	}
}

// The close withdraws every open ask of its issue and the reopen restores them, in two halves
// each, so their document work runs in the transaction's read phase, before its first write
// (INFRA-636). The first half (prepareWithdrawal, prepareRestoration) reads the asks and writes
// their blocks and copies into the issue's documents (docs.WriteIssueAskStates), whose writes queue
// on ctx's ledger; the second (recordWithdrawnAsksTx, recordRestoredAsksTx) queues each ask's row
// write and event after them, so in the write phase every document write comes before the first
// ask event, as the close and the reopen order them. Each event's thread_logins is read by its own
// insert, after its ask's write (events.ThreadLoginsOf). The reopen's second half also does its
// follow of the versions a settlement wrote while the issue was closed, whose reads and renders
// are document work, so a reopen runs both halves in its read phase, one after the other.
//
// ctx is joined to tx (Docs.Join) and ledger is its ledger; the caller holds the issue's owner
// lock and has locked every event owner it appends to (LockOwners) before calling, and commits
// through the ledger and publishes the returned events once it has.

// prepareWithdrawal is the close's first half: it reads every open ask of issueKey and writes the
// blocks showing them in the issue's documents, and their copies, resolved, while the rows still
// read open (docs.WriteIssueAskStates classifies copies by the rows as they stand). Unindexed
// blocks are the close's final sweep's to mark (sweepClosedIssueAsks). It answers the open asks,
// oldest id first, for recordWithdrawnAsksTx.
func (s *server) prepareWithdrawal(ctx context.Context, tx pgx.Tx, issueKey string, actor model.Actor) ([]model.Ask, error) {
	open, shown, err := s.readOpenIssueAsks(ctx, tx, issueKey)
	if err != nil {
		return nil, err
	}
	if _, err := s.deps.Docs.WriteIssueAskStates(ctx, issueKey, shown, actor, false); err != nil {
		return nil, err
	}
	return open, nil
}

// readOpenIssueAsks reads every open ask of issueKey, oldest id first, in tx, which the caller holds
// the issue's owner lock in, and answers them beside the same asks as their blocks show them once
// withdrawn: resolved. WriteIssueAskStates writes nothing from a resolution. The rows are read
// plainly: every writer of an issue's asks takes the issue's owner lock first (store.LockOwner),
// so none moves them while the caller holds it.
func (s *server) readOpenIssueAsks(ctx context.Context, tx pgx.Tx, issueKey string) ([]model.Ask, []model.Ask, error) {
	open, err := s.readIssueAsks(ctx, tx, `
		select `+askRowColumns+`
		`+askRowFrom+`
		where a.issue_key = $1 and a.state = 'open'
		order by a.id
	`, issueKey)
	if err != nil {
		return nil, nil, err
	}
	shown := make([]model.Ask, len(open))
	for index, ask := range open {
		ask.State = "resolved"
		shown[index] = ask
	}
	return open, shown, nil
}

// recordWithdrawnAsksTx is the close's second half: it records each of open, the open asks of
// issueKey readOpenIssueAsks read, resolved with kind withdrawn, naming actor, the closer, and
// queues one ask.resolved event for each, whose actor is the closer and whose owner is the issue.
// It answers the asks as withdrawn and the events, filled in once Commit has run the write phase.
func (s *server) recordWithdrawnAsksTx(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, issueKey string, open []model.Ask, actor model.Actor) ([]model.Ask, []*model.Event, error) {
	reason := withdrawnReason(issueKey)
	withdrawn := make([]model.Ask, 0, len(open))
	appended := make([]*model.Event, 0, len(open))
	for _, ask := range open {
		ask, err := docs.WriteAskResolution(ctx, tx, ask, model.AskResolutionWithdrawn, reason, actor)
		if err != nil {
			return nil, nil, err
		}
		event, err := s.queueLoggedEvent(ledger, issueOwner(issueKey).event(
			"ask.resolved", actor, model.NewAskEventPayload(ask, model.ReferenceChanges{}),
		), events.ThreadLoginsOf(ask.ID), "", "")
		if err != nil {
			return nil, nil, err
		}
		withdrawn = append(withdrawn, ask)
		appended = append(appended, event)
	}
	return withdrawn, appended, nil
}

// restoration is what the reopen's first half leaves for its second (prepareRestoration,
// recordRestoredAsksTx): the asks it wrote back open and the approval requests it left resolved,
// each oldest id first, and the versions the reopen follows (docs.Service.ClosedIssueVersions).
type restoration struct {
	restored     []model.Ask
	leftResolved []model.Ask
	versions     []docs.ClosedIssueVersion
}

// prepareRestoration is the reopen's first half: it reads every ask of issueKey a close withdrew
// whose document is not deleted (restorableAsk), so an ask of a deleted document stays closed
// for its document's restore, and writes each back open, with no answer and no resolution,
// keeping everything else (an
// approval request its id, approval and hand-back, so its turn is the one it had)
// (docs.WriteRestoredAsks), then writes the blocks showing them and their copies open, reading the
// rows as those writes leave them. It answers the restored asks, the approval requests it left
// resolved and the versions it read, for recordRestoredAsksTx.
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
// the issue (docs.Service.ClosedIssueVersions), and judges each approval request by the form of
// The Spec (specFormOf, spec_form.go) at the versions it names once the follow has moved it
// (docs.FollowedDocuments), which are the versions it names when the reopen ends. A request with a
// covered document whose text breaks the form at those versions is not opened again: its
// resolution is queued, with kind resolved and the findings as its reason (specform.ActRestore),
// naming actor, and recordRestoredAsksTx queues its one ask.resolved event. It has no block, so no
// document write changes, and the resolution takes it out of withdrawnAsk, so no later restore or
// repair finds it again. Its author reads the findings, which name the version that broke the
// form. The requests that pass are written back open after the judgment.
func (s *server) prepareRestoration(ctx context.Context, tx pgx.Tx, issueKey string, actor model.Actor) (restoration, error) {
	withdrawn, err := s.readIssueAsks(ctx, tx, `
		select `+askRowColumns+`
		`+askRowFrom+`
		where a.issue_key = $1 and `+restorableAsk+`
		order by a.id
	`, issueKey)
	if err != nil {
		return restoration{}, err
	}
	requests, others := splitRestoredAsks(withdrawn)
	if err := docs.WriteRestoredAsks(ctx, tx, others); err != nil {
		return restoration{}, err
	}
	if _, err := s.deps.Docs.WriteIssueAskStates(ctx, issueKey, others, actor, false); err != nil {
		return restoration{}, err
	}
	if err := s.deps.Docs.MarkReopenOwedAskDocuments(ctx, issueKey); err != nil {
		return restoration{}, err
	}
	versions, err := s.deps.Docs.ClosedIssueVersions(ctx, issueKey)
	if err != nil {
		return restoration{}, err
	}
	result, err := s.openRestoredRequests(ctx, tx, withdrawn, requests, versions, actor)
	if err != nil {
		return restoration{}, err
	}
	result.versions = versions
	return result, nil
}

// reopenedAsk is ask as a restore writes it back open (docs.WriteRestoredAsks): open, with no
// answer and no resolution, and everything else as it was.
func reopenedAsk(ask model.Ask) model.Ask {
	ask.State = "open"
	ask.Answer = nil
	ask.Resolution = nil
	return ask
}

// splitRestoredAsks parts closed, the asks a restore opens again, into the approval requests among
// them, as they stand, which the restore judges by the form of The Spec before it opens them
// (openRestoredRequests), and every other ask, written back open (reopenedAsk), each oldest id
// first as closed is.
func splitRestoredAsks(closed []model.Ask) (requests, others []model.Ask) {
	for _, ask := range closed {
		if ask.Kind == "approval" && ask.Approval != nil {
			requests = append(requests, ask)
			continue
		}
		others = append(others, reopenedAsk(ask))
	}
	return requests, others
}

// openRestoredRequests judges each of requests, the approval requests among closed that a restore
// opens again, by the form of The Spec at the versions it names once versions are followed
// (docs.FollowedDocuments; none for a document's restore, which follows no version), and writes
// back open each that passes (docs.WriteRestoredAsks). One whose covered document's text breaks
// the form is left resolved, with the findings as its reason (specform.ActRestore), naming actor.
// It answers closed as the restore leaves it: the asks written back open, oldest id first, and the
// requests left resolved, for the restore's events (queueRestoredAskEvents).
func (s *server) openRestoredRequests(ctx context.Context, tx pgx.Tx, closed, requests []model.Ask, versions []docs.ClosedIssueVersion, actor model.Actor) (restoration, error) {
	var result restoration
	left := map[string]bool{}
	opening := make([]model.Ask, 0, len(requests))
	for _, ask := range requests {
		form, err := s.deps.SpecForm.specFormOf(ctx, tx, docs.FollowedDocuments(ask.Approval.Documents, versions), specform.ActRestore)
		if err != nil {
			return restoration{}, err
		}
		if refusal := form.refusal(specform.ActRestore); refusal != nil {
			resolved, err := docs.WriteAskResolution(ctx, tx, ask, specFormRestoreResolution, refusal.Error(), actor)
			if err != nil {
				return restoration{}, err
			}
			result.leftResolved = append(result.leftResolved, resolved)
			left[ask.ID] = true
			continue
		}
		opening = append(opening, reopenedAsk(ask))
	}
	if err := docs.WriteRestoredAsks(ctx, tx, opening); err != nil {
		return restoration{}, err
	}
	result.restored = make([]model.Ask, 0, len(closed)-len(left))
	for _, ask := range closed {
		if !left[ask.ID] {
			result.restored = append(result.restored, reopenedAsk(ask))
		}
	}
	return result, nil
}

// specFormRestoreResolution is the resolution kind of an approval request a restore leaves
// resolved for the form of The Spec: resolved, not withdrawn, so withdrawnAsk no longer holds for it.
const specFormRestoreResolution = "resolved"

// recordRestoredAsksTx is the reopen's second half: it indexes the parts of each of
// restore.restored, the asks prepareRestoration wrote back open, and queues one ask.opened event
// for each, whose actor is actor, the reopener, as settlement's own restoration of an ask appends,
// and then one ask.resolved event in actor's name for each of restore.leftResolved, the approval
// requests prepareRestoration left resolved.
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
// back open, and queues one ask.opened event for each to eventOwner, whose actor is actor, as
// settlement's own restoration of an ask appends, and then one ask.resolved event in actor's name
// for each of restore.leftResolved, the approval requests it left resolved. The issue's reopen
// (recordRestoredAsksTx) and a document's restore (restoreDocumentAsks) queue them alike. It
// answers the events, filled in once Commit has run the write phase.
func (s *server) queueRestoredAskEvents(ctx context.Context, ledger *docs.Ledger, eventOwner owner, restore restoration, actor model.Actor) ([]*model.Event, error) {
	appended := make([]*model.Event, 0, len(restore.restored)+len(restore.leftResolved))
	restoredAt := time.Now().UTC()
	for _, ask := range restore.restored {
		// The restore took each ask's answer off, which removes its answer part: the index is
		// queued after the row write that took it off (docs.WriteRestoredAsks), and the ask.opened
		// names what that moved and stamps the part rows the index leaves with its own id, so a
		// ?since= read lists them. The restore holds the parts alone, so their step reconciles
		// the question's references too (questionReconciled false).
		changes, err := s.queueAskParts(ctx, ledger, ask, nil, restoredAt, false, model.ReferenceChanges{})
		if err != nil {
			return nil, err
		}
		event, err := s.queueLoggedEvent(ledger, eventOwner.event(
			"ask.opened", actor, model.NewAskEventPayload(ask, changes),
		), events.ThreadLoginsOf(ask.ID), "ask", ask.ID)
		if err != nil {
			return nil, err
		}
		appended = append(appended, event)
	}
	for _, ask := range restore.leftResolved {
		// Queued after the resolution's own write (openRestoredRequests), so its thread_logins are
		// read once the resolution is in, as every ask event's are.
		event, err := s.queueLoggedEvent(ledger, eventOwner.event(
			"ask.resolved", actor, model.NewAskEventPayload(ask, model.ReferenceChanges{}),
		), events.ThreadLoginsOf(ask.ID), "", "")
		if err != nil {
			return nil, err
		}
		appended = append(appended, event)
	}
	return appended, nil
}

// documentAsksOf selects, from askRowFrom, the asks of the document $1 that its delete withdraws
// and its restore opens: its block asks (block_artifact_id) and its approval requests
// (approval->>'artifact_id'). The caller appends the state it reads and the order.
var documentAsksOf = `
		select ` + askRowColumns + `
		` + askRowFrom + `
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
// gives, naming actor, with one ask.resolved event each, to the document's owner
// (ownerForArtifact), the delete's own artifact.removed's. An answered or resolved ask stays as it
// is, and so does an ask on a passage of the document, as a comment does. An ask the close of the
// document's issue withdrew becomes document_deleted with an ask.resolved event of its own whose
// thread_logins is [] (the ask stayed closed, so it moves no Inbox row, and the event keeps the
// ask shadow at every cut equal to the live read), so the issue's reopen leaves it closed
// (restorableAsk) and the document's restore opens it. The delete writes nothing into the
// document: its blocks keep showing each ask as it stood, for the restore.
//
// Another document of the owner that shows a copy of an open block ask withdrawn here owes its
// settlement, which the delete marks and arms once it commits (docs.SettleCopiesOf). That
// settlement finds the withdrawn ask no source (readCopiedAskSources), so the copy opens an ask
// of its own, which it keeps after the restore. Every ask's copies are marked in one call, before
// every resolution and every event, so every copy lock comes before the first pending row, and a
// project's copy lock comes after the room's lock the delete holds, the order a settlement takes
// them in. A copy the document holds of another
// document's ask is that document's, and nothing here touches it. It answers the events, filled in
// once Commit has run the write phase.
func (s *server) withdrawDocumentAsks(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, artifact model.Artifact, actor model.Actor) ([]*model.Event, error) {
	closing, err := s.readIssueAsks(ctx, tx, documentAsksOf+`(a.state = 'open' or `+withdrawnAsk+`)
		order by a.id
	`, artifact.ID)
	if err != nil {
		return nil, err
	}
	var copied []model.Ask
	for _, ask := range closing {
		if ask.State == "open" && ask.BlockID != nil {
			copied = append(copied, ask)
		}
	}
	if err := s.deps.Docs.SettleCopiesOf(ctx, copied...); err != nil {
		return nil, err
	}
	reason := deleteWithdrawnReason(artifact.Name)
	appended := make([]*model.Event, 0, len(closing))
	for _, ask := range closing {
		withdrawn, err := docs.WriteAskResolution(ctx, tx, ask, model.AskResolutionDocumentDeleted, reason, actor)
		if err != nil {
			return nil, err
		}
		payload := model.NewAskEventPayload(withdrawn, model.ReferenceChanges{})
		var logins *events.Logins
		if ask.State == "open" {
			logins = events.ThreadLoginsOf(withdrawn.ID)
		} else {
			// The ask stayed closed, so this rewrite moves no Inbox row: name [] rather than
			// leaving thread_logins absent (which the web treats as an older server and refreshes
			// every viewer's Replies for).
			payload.ThreadLogins = []string{}
		}
		event, err := s.queueLoggedEvent(ledger, ownerForArtifact(artifact).event(
			"ask.resolved", actor, payload,
		), logins, "", "")
		if err != nil {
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
// ask.resolved for a request left resolved, to the document's owner (queueRestoredAskEvents). The
// approval carry takes this opening as the reopen's (docs.reopenRestoredSince). On a closed issue
// each becomes withdrawn, as the close leaves an ask, with the close's reason, its block written
// resolved as the close's sweep writes it, and one ask.resolved event each carrying
// thread_logins [] (moving no Inbox row, while keeping the ask shadow at every cut equal to the
// live read), so the issue's reopen opens it (restorableAsk). It answers the events, filled in
// once Commit has run the write phase.
func (s *server) restoreDocumentAsks(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, artifact model.Artifact, open bool, actor model.Actor) ([]*model.Event, error) {
	withdrawn, err := s.readIssueAsks(ctx, tx, documentAsksOf+documentDeletedAsk+`
		order by a.id
	`, artifact.ID)
	if err != nil || len(withdrawn) == 0 {
		return nil, err
	}
	if !open {
		reason := withdrawnReason(*artifact.IssueKey)
		closed := make([]model.Ask, 0, len(withdrawn))
		for _, ask := range withdrawn {
			ask, err := docs.WriteAskResolution(ctx, tx, ask, model.AskResolutionWithdrawn, reason, actor)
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
		for _, ask := range closed {
			payload := model.NewAskEventPayload(ask, model.ReferenceChanges{})
			// The ask stayed closed, so this rewrite moves no Inbox row: name [] rather than
			// leaving thread_logins absent.
			payload.ThreadLogins = []string{}
			event, err := s.queueEvent(ledger, eventOwner.event("ask.resolved", actor, payload))
			if err != nil {
				return nil, err
			}
			appended = append(appended, event)
		}
		return appended, nil
	}
	requests, others := splitRestoredAsks(withdrawn)
	if err := docs.WriteRestoredAsks(ctx, tx, others); err != nil {
		return nil, err
	}
	if err := s.deps.Docs.WriteDocumentAskStates(ctx, artifact.ID, others, actor); err != nil {
		return nil, err
	}
	restore, err := s.openRestoredRequests(ctx, tx, withdrawn, requests, nil, actor)
	if err != nil {
		return nil, err
	}
	return s.queueRestoredAskEvents(ctx, ledger, ownerForArtifact(artifact), restore, actor)
}

// sweepClosedIssueAsks is the close's last pass over its issue's documents, run once the close
// has committed. The commit's notification (migration 20261101181500's trigger) closes the issue's
// rooms on every process, so a room stops taking a browser's ask block within moments of it; the
// sweep catches the blocks written before then. In a transaction of its own, holding the issue's
// owner lock, it writes the blocks of withdrawn - the asks the close withdrew - and of every
// other resolved block ask of the issue, and their copies, again, from their rows as they now
// stand, writes the copies of every answered block ask of the issue from its row with the answer
// left out (docs.WriteIssueAskStates), and writes resolved every readable ask block no settlement
// has indexed: one a browser wrote into the room after the close forked it, or one whose
// settlement failed before the close. Each such block is logged. An issue reopened in the meantime
// is left alone. The sweep never fails the close: an error is logged. A block a room stores after
// the sweep, before its process has heard of the close, leaves its document owing a settlement,
// which runs on the closed issue: it saves the block resolved and opens no ask for it. The
// repair's interval pass sweeps a closed issue's document that still owes a settlement when it
// runs (RunIssueAskRepair).
//
// ctx must not end when the client goes away (outlivingTheClient), and no transaction is open.
func (s *server) sweepClosedIssueAsks(ctx context.Context, issueKey string, withdrawn []model.Ask, actor model.Actor) {
	if err := s.sweepClosedIssueAsksTx(ctx, issueKey, withdrawn, actor); err != nil {
		slog.Error("dispatch: sweep the ask blocks of a closed issue", "issue", issueKey, "error", err)
	}
}

func (s *server) sweepClosedIssueAsksTx(ctx context.Context, issueKey string, withdrawn []model.Ask, actor model.Actor) error {
	tx, err := s.begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	documentCtx, ledger := s.deps.Docs.Join(ctx, tx)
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
		select `+askRowColumns+`
		`+askRowFrom+`
		where a.issue_key = $1 and (a.id = any($2::uuid[]) or (a.state in ('resolved', 'answered') and a.block_id is not null))
		order by a.id
	`, issueKey, withdrawnIDs)
	if err != nil {
		return nil, err
	}
	return s.deps.Docs.WriteIssueAskStates(ctx, issueKey, append(current, withdrawing...), actor, true)
}

// readIssueAsks reads the asks query selects (askRowColumns from askRowFrom), with their opening
// event ids, as the ask.* event payloads carry them.
func (s *server) readIssueAsks(ctx context.Context, tx pgx.Tx, query string, args ...any) ([]model.Ask, error) {
	rows, err := tx.Query(ctx, query, args...)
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
