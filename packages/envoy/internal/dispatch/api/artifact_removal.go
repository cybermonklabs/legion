package api

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// removeArtifact answers DELETE /api/v1/artifacts/{id}: the delete of a document
// (deleteArtifactAs), by the caller correctionActor resolves from the body's actor, a body the
// request may leave out, which this /api/v1 route reads itself (decodeOptionalJSON).
func (s *server) removeArtifact(w http.ResponseWriter, r *http.Request) {
	var input actorInput
	if !s.decodeOptionalJSON(w, r, &input) {
		return
	}
	s.deleteArtifactAs(w, r, input.Actor)
}

// removeArtifactV2 answers DELETE /api/v2/artifacts/{id}: the delete DELETE /api/v1/artifacts/{id}
// makes (deleteArtifactAs), with the body the /api/v2 decoder read.
func (s *server) removeArtifactV2(w http.ResponseWriter, r *http.Request) {
	s.deleteArtifactAs(w, r, v2Body[actorInput](r).Actor)
}

// deleteArtifactAs deletes the document the path's {id} names, a document of an issue, open or
// closed, or of a project, written in or not, and answers 204 and no body. Dispatch keeps every
// row of it - its versions, its edits, its comments, asks, reviews, check results and links - and
// marks the document deleted, with the time and the actor that deleted it, in its row of
// artifact_deletions (deleted_at and deleted_by), so a restore brings the document back whole
// (restoreArtifact). It deletes no row of the document: no artifact, no version, and no row of
// document_search (migration 20261101182447), whose rows no trigger deletes either. A build
// before the deleted mark removes a document nobody wrote in instead, and that removal deletes
// the document's rows itself, document_search's among them, in its own transaction.
//
// The mark's statement adds one to the row's count of deletes (artifact_deletions.delete_count) as
// well, which the restore leaves as it is. A room that was open when this commits recorded the
// count it loaded at, so it is behind the row's from here on, and the append gate refuses what it
// holds whether the document's restore has committed by the time its append arrives or not
// (docs.gateAppend).
//
// The mark's write moves the document's question-map revision: the two triggers of
// artifact_deletions (migration 20261210055750), which run artifact_deletions_question_revisions,
// bump the document (question_document_bump) for each write of its mark, as every other table a
// question map reads has triggers that move its keys, so a question-map poll that holds a tag
// sealed before the delete is not answered 304 from the revision tables: it reads the map again,
// and is refused 410 ARTIFACT_DELETED by the mark (readQuestionMapWithTag). The restore's clear of
// the mark moves it too.
//
// The caller is the correction's (correctionActor): the session the credential proves or the body
// names, or the person whose own credential names nothing. Any writer of the document's project
// deletes it: the route holds a token to its project (scopeProject, PROJECT_SCOPE) and refuses a
// read-only one (READ_ONLY_TOKEN), and names no scope of its own.
//
// It takes the document owner's lock and every linked ask owner's lock together, in the store's
// lock-key order (beginDocumentMarkWrite), before the room or any copy lock. A project document
// takes its project's upload lock first, as a project upload does. Dependency discovery is
// revalidated under the acquired owners; a changed set releases the attempt's locks before retrying.
//
// The refusals read the row beginDocumentMarkWrite re-read under the owner's lock, before the
// room's lock, so a delete it refuses waits for no lock a room's batch, a compaction or a snapshot
// holds: a file, an image and a file of an agent's conversation, which are no document
// (deletedNotDocumentRefusal), and the issue's primary document and a document that plays a role
// (documentNotDeletableRefusal). A decisions document the decisions step still owes
// (decisions_documents(), migration 20261117093337) is refused 409 ARTIFACT_NOT_DELETABLE too: the
// step reads such a document at its next pass whatever its mark, so a delete would put the deleted
// words in the spec, and once the step has converted and retired it the delete takes it. A
// document already deleted is answered 204 there too, with nothing written and no event appended:
// the first delete's mark and event stand.
//
// Every lock the delete waits for after the owner's lock waits at most
// artifactRemovalLockTimeout: the room's, and each lock its reads and its writes take. A wait past
// it ends the statement, the transaction rolls back with nothing written, and the route answers as
// it answers any statement that failed.
//
// Under both locks, and before the mark, the delete withdraws the document's asks: each open block
// ask and each open approval request of it is resolved document_deleted with an ask.resolved, and
// each ask its issue's close withdrew becomes document_deleted with an ask.resolved marked quiet
// and carrying no thread logins, which notifies no one (withdrawDocumentAsks), and the restore
// opens them again; another document showing a copy of an open block ask owes the settlement that
// opens the copy's own ask.
//
// The transaction runs in two phases (Docs.Join): the locks and the reads first, holding no
// transaction id, then one batch of every write in the order made - the asks' resolutions and
// events, the mark, the room-sync notification and the artifact.removed event - and the commit.
// The notification tells every process to close its room of the document from the commit
// (docs.AnnounceDocumentRemoved), and the deleting process closes its own after the commit
// (docs.Service.CloseDeletedRoom). Each of those closes comes after the commit, so each reads the
// mark again, under the document owner's lock, and holds that lock until the room is closed: a
// restore committed first (restoreArtifact, which takes that lock before it clears the mark)
// leaves the room open, and a restore that comes meanwhile waits for the close. The event is
// appended to the owner ownerForArtifact names - the issue's history for an issue document, the
// document's own events for a project document, whose row stays - and its payload is {artifact},
// the document as it stood before the delete, the shape the release before this one wrote; its
// actor and its time are who deleted it and when. It states nothing of the document's node,
// which stays live in the store as a deleted comment's does, with every changed_by_run out of it,
// which neither the delete nor the restore retracts or appends, so a run that changed the
// document lists and counts it through the delete and the restore alike: every read of the node
// reads the row's mark beside it. Nor does it state a lens on the document gone: the row each
// lens recorded still stands at the document's address, so no lens on it is stale
// (refs.StaleSQL). A write of a new lens, finding or risk on the deleted document, and a write of
// the state, the settle or a pointer of its node or of a node that stands on it, is 410
// ARTIFACT_DELETED (refuseDeletedDocumentParents, refuseDeletedStandingDocument).
func (s *server) deleteArtifactAs(w http.ResponseWriter, r *http.Request, supplied *model.Actor) {
	actor, ok := s.correctionActor(w, r, supplied)
	if !ok {
		return
	}
	ctx := r.Context()
	tx, artifact, _, ok := s.beginDocumentMarkWrite(w, r)
	if !ok {
		return
	}
	defer tx.Rollback(ctx)
	if refusal := deletedNotDocumentRefusal(artifact, "deleted"); refusal != nil {
		s.writeHandlerError(w, r, refusal)
		return
	}
	if refusal := documentNotDeletableRefusal(artifact); refusal != nil {
		s.writeHandlerError(w, r, refusal)
		return
	}
	// kept for one release: decisions-step
	var owedToTheStep bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from decisions_documents() where id = $1)`, artifact.ID).Scan(&owedToTheStep); err != nil {
		s.writeHandlerError(w, r, fmt.Errorf("read whether the decisions step owes %s: %w", artifact.ID, err))
		return
	}
	if owedToTheStep {
		s.writeHandlerError(w, r, errorf(apicode.ArtifactNotDeletable,
			"artifact %s (%s) is not deletable: the decisions step has not yet moved it into the spec", artifact.Slug, artifact.Name))
		return
	}
	if artifact.DeletedAt != nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	// From here on each lock the delete waits for, the room's first, waits at most
	// artifactRemovalLockTimeout; the owner's lock above was waited for as every writer of the
	// issue waits for it.
	if _, err := tx.Exec(ctx, artifactRemovalLockTimeout); err != nil {
		s.writeHandlerError(w, r, fmt.Errorf("bound the lock waits of the delete of %s: %w", artifact.ID, err))
		return
	}
	if err := docs.LockDocumentRoom(ctx, tx, artifact.ID); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	documentCtx, ledger := s.deps.Docs.Join(ctx, tx)
	defer ledger.Discard()
	events, err := s.withdrawDocumentAsks(documentCtx, tx, ledger, artifact, actor)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	deletedBy, err := encodeJSON(actor)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := queueExec(ledger, deletedMarkStatement, artifact.ID, deletedBy); err != nil {
		s.writeHandlerError(w, r, fmt.Errorf("mark the document %s deleted: %w", artifact.ID, err))
		return
	}
	// Sent inside the transaction, so a delete that fails to commit closes nobody's room.
	if err := docs.AnnounceDocumentRemoved(documentCtx, tx, artifact.ID); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	removed, err := s.queueEvent(ledger, ownerForArtifact(artifact).event(
		"artifact.removed", actor, map[string]any{"artifact": artifact},
	))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := ledger.Commit(ctx); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.publish(ctx, appendedEvents(append(events, removed)...)...)
	// The close outlives the request: a caller that hung up still leaves no room of this process
	// open on the deleted document. It closes nothing where a restore has committed since. A room
	// this server could not close is logged, not answered: the document is deleted, which is what
	// the caller asked for.
	if err := s.deps.Docs.CloseDeletedRoom(context.WithoutCancel(ctx), artifact.ID); err != nil {
		slog.Error("dispatch: close the editor room of a deleted document", "artifact", artifact.ID, "error", err)
	}
	w.WriteHeader(http.StatusNoContent)
}

// deletedMarkStatement is the delete's write of the document's deleted mark (deleteArtifactAs), $1
// the document's id and $2 the actor that deletes it: it marks the document's row of
// artifact_deletions, inserting it for a document never deleted before, and counts the delete, in
// the one statement, whose write the table's trigger answers with the bump of the document's
// question-map revision (question_document_bump). The lock-order test holds the delete at it
// (documentDeleteWithdrawing), so the two read one text.
//
// It locks the document's row of artifact_deletions, the row it writes, and takes no lock on a row
// of artifacts stronger than its foreign key's key share (below):
// the delete holds the owner's lock and the room's (the order the header of deleteArtifactAs
// gives) from its read phase to its commit, and every reader or writer that serialises with the
// mark does so on one of those two locks - the append gate, a room's load and a socket's count on
// the room's, a writer of the document and the read that finds it deleted under its owner on the
// owner's - while no statement of this module locks an artifacts row outside the owner lock's own
// sites (TestNoForUpdateOnOwnerTables). The insert's foreign key takes the artifacts row for key
// share, as every child insert of the document does. A document whose artifacts row has gone
// marks nothing, so its trigger bumps nothing.
const deletedMarkStatement = `
	insert into artifact_deletions as d (artifact_id, deleted_at, deleted_by, delete_count)
	select a.id, now(), $2::jsonb, 1 from artifacts a where a.id = $1
	on conflict (artifact_id) do update
		set deleted_at = excluded.deleted_at, deleted_by = excluded.deleted_by, delete_count = d.delete_count + 1`

// artifactRemovalLockTimeout bounds each lock wait of a document's delete once it holds the
// owner's lock: the document's room, and the rows its reads and its writes take. Every comment,
// ask and upload of the issue queues behind that owner lock, so a delete that meets a lock it
// cannot take gives up rather than hold them for as long as the lock's holder lives: Postgres ends
// the waiting statement with lock_not_available (55P03), the transaction rolls back with nothing
// written, and the route answers 500 INTERNAL, as it answers any statement that failed
// (writeHandlerError). The document stands as it was, and the delete sent again once the holder
// lets go deletes it.
//
// It is set after the owner lock, which it leaves unbounded: every writer of the issue waits its
// turn for that lock, and its holder writes and commits. It is five seconds, the bound the
// migration runner gives every migration (pgmigrate.LockTimeout), and not the 200 ms of a
// search's progress read (embeddingProjectKeysFilledLockWait), whose answer that search can do
// without. The delete waits on purpose for a room's own writer - a batch of browser updates, a
// compaction, a snapshot - to let the room's lock go, so that the mark commits between two of the
// room's writes, and 200 ms would refuse a delete behind any such writer that ran longer.
const artifactRemovalLockTimeout = `set local lock_timeout = '5s'`

// restoreArtifact answers POST /api/v1/artifacts/{id}/restores and POST
// /api/v2/artifacts/{id}/restores, one row the decoder reads the body {actor?} of at both: the
// restore of a deleted document, which clears its mark, opens the asks its delete withdrew, arms
// the settlement the document owes, appends artifact.restored with {artifact}, the document's row
// as the restore leaves it with no versions and no approval, the shape artifact.removed carries,
// and answers that document with its versions and its approval, as GET /api/v1/artifacts/{id}
// reads it. The caller, the locks and their order (owner's lock, then the document's room) are
// the delete's (deleteArtifactAs), and so is the refusal of a file, an image and a file of an
// agent's conversation. A live document is answered as it stands, with nothing written and no
// event appended, from the row read under the owner's lock and before the room's, its actors read
// as the caller reads them on that transaction (answerOn).
//
// It runs in two phases as the delete does. The clear of the mark is the first write it queues,
// so every write after it in the batch reads the document live. The asks its delete withdrew
// (document_deleted) open on an open issue and for a project document, as the issue's reopen
// opens the asks its close withdrew, and become withdrawn on a closed issue, for its reopen
// (restoreDocumentAsks); no other ask moves. The document's blocks are written as those asks now
// stand in the read phase (docs.Service.WriteDocumentAskStates), before the route takes the
// room's lock, since that live write asks the other processes to flush any room they hold before
// it takes the writer slot and the document's advisory lock (docs/livewrite.go). A room that a
// browser held open across the delete, which this process has not closed yet, is behind the
// document's count of deletes, which the restore leaves as it is: the write reads the document
// from the store and stores nothing of that room, which the gate would refuse while the row, with
// its clear still queued, reads deleted (docs.Service.readFork), and the restore answers as it
// does for any other room. The room's lock follows, re-entered where that write took it. Then the
// document is marked owing a settlement, which is armed once the restore commits
// (docs.Service.SettleRestoredDocument): the settlement its pending row names runs, so an edit
// typed before the delete that no settlement saved is in the document again, and its blocks and
// the copies it holds of other documents' asks show those asks as they now stand. The answer is
// read on the transaction between its write phase and its commit (Ledger.CommitReading), so the
// approval it carries reads an approval request the restore opened.
func (s *server) restoreArtifact(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.correctionActor(w, r, v2Body[actorInput](r).Actor)
	if !ok {
		return
	}
	ctx := r.Context()
	tx, artifact, open, ok := s.beginDocumentMarkWrite(w, r)
	if !ok {
		return
	}
	defer tx.Rollback(ctx)
	defer answerOn(w, tx)()
	if refusal := deletedNotDocumentRefusal(artifact, "restored"); refusal != nil {
		s.writeHandlerError(w, r, refusal)
		return
	}
	if artifact.DeletedAt == nil {
		if err := loadArtifactDetails(ctx, tx, []*model.Artifact{&artifact}); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, artifact)
		return
	}
	documentCtx, ledger := s.deps.Docs.Join(ctx, tx)
	defer ledger.Discard()
	if err := queueExec(ledger, clearedMarkStatement, artifact.ID); err != nil {
		s.writeHandlerError(w, r, fmt.Errorf("clear the deleted mark of the document %s: %w", artifact.ID, err))
		return
	}
	restored := artifact
	restored.DeletedAt, restored.DeletedBy = nil, nil
	events, err := s.restoreDocumentAsks(documentCtx, tx, ledger, restored, open, actor)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := docs.LockDocumentRoom(ctx, tx, artifact.ID); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := s.deps.Docs.SettleRestoredDocument(documentCtx, restored.ID); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	// The event carries the row as the restore leaves it, the shape artifact.removed carries, so it
	// does not grow with the document's versions; the answer carries the versions and the approval.
	event, err := s.queueEvent(ledger, ownerForArtifact(restored).event(
		"artifact.restored", actor, map[string]any{"artifact": restored},
	))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := ledger.CommitReading(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return loadArtifactDetails(ctx, tx, []*model.Artifact{&restored})
	}); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.publish(ctx, appendedEvents(append(events, event)...)...)
	WriteJSON(w, http.StatusOK, restored)
}

// clearedMarkStatement is the restore's clear of the document's deleted mark (restoreArtifact), $1
// the document's id: it clears the mark of the document's row of artifact_deletions, leaving the
// row and its count of deletes, and the table's trigger answers the clear with the bump of the
// document's question-map revision (question_document_bump). It locks that row of
// artifact_deletions and no row of artifacts, under the owner's lock and the room's the restore
// holds, as deletedMarkStatement does and for its reason. The lock-order test holds each restore
// at it (documentRestoreSteps), so the two read one text.
const clearedMarkStatement = `
	update artifact_deletions d set deleted_at = null, deleted_by = null where d.artifact_id = $1`

// Dependency discovery reads owner keys only. The savepoint releases every lock of a stale
// attempt, as lockPatchOwnersAndParent does, so a new dependency never adds an earlier-order lock
// behind an owner or room already held. The document is admitted and re-read under request sight.
func (s *server) beginDocumentMarkWrite(w http.ResponseWriter, r *http.Request) (pgx.Tx, model.Artifact, bool, bool) {
	ctx := r.Context()
	artifact, err := loadArtifactRowByID(ctx, s.deps.Store.Pool, r.PathValue("id"))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return nil, model.Artifact{}, false, false
	}
	tx, err := s.begin(ctx)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return nil, model.Artifact{}, false, false
	}
	refused := func(err error) (pgx.Tx, model.Artifact, bool, bool) {
		_ = tx.Rollback(ctx)
		s.writeHandlerError(w, r, err)
		return nil, model.Artifact{}, false, false
	}
	for range resolutionAttempts {
		owners, err := documentMarkOwners(ctx, tx, artifact)
		if err != nil {
			return refused(err)
		}
		attempt, err := tx.Begin(ctx)
		if err != nil {
			return refused(err)
		}
		if artifact.IssueKey == nil && artifact.Project != "" {
			err = docs.LockProjectArtifacts(ctx, attempt, artifact.Project)
		}
		if err == nil {
			err = store.LockOwners(ctx, attempt, owners...)
		}
		var locked model.Artifact
		var current []store.Owner
		if err == nil {
			locked, err = loadArtifactRowByID(ctx, attempt, artifact.ID)
		}
		if err == nil {
			current, err = documentMarkOwners(ctx, attempt, locked)
		}
		if err != nil {
			_ = attempt.Rollback(ctx)
			return refused(err)
		}
		if !slices.Equal(owners, current) {
			if err := attempt.Rollback(ctx); err != nil {
				return refused(err)
			}
			artifact = locked
			continue
		}
		open := true
		if locked.IssueKey != nil {
			_, open, err = ownerStatus(ctx, ownerForArtifact(locked), pooledOwnerRead(attempt), readsDeleted)
		}
		if err == nil {
			err = attempt.Commit(ctx)
		}
		if err != nil {
			_ = attempt.Rollback(ctx)
			return refused(err)
		}
		return tx, locked, open, true
	}
	return refused(fmt.Errorf("document dependencies changed while acquiring its write locks; nothing was applied"))
}

// Hidden dependency keys are used only to acquire locks. No hidden row enters the mark's
// response, and all dependent state is read afresh once the complete owner set is held.
func documentMarkOwners(ctx context.Context, tx pgx.Tx, artifact model.Artifact) ([]store.Owner, error) {
	var owners []store.Owner
	switch {
	case artifact.IssueKey != nil:
		owners = append(owners, store.IssueOwner(*artifact.IssueKey))
	case artifact.Project != "":
		owners = append(owners, store.ArtifactOwner(artifact.ID))
	}
	if artifact.Kind != "doc" {
		return owners, nil
	}
	err := store.AsOwner(ctx, tx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			select distinct a.issue_key, case when a.issue_key is null then a.artifact_id end
			from asks a
			where a.block_artifact_id = $1::uuid or (a.kind = 'approval' and a.approval->>'artifact_id' = $1::text)
			order by 1, 2
		`, artifact.ID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var issue, document *string
			if err := rows.Scan(&issue, &document); err != nil {
				return err
			}
			if own := store.OwnerOf(issue, document); own != nil && (len(owners) == 0 || *own != owners[0]) {
				owners = append(owners, *own)
			}
		}
		return rows.Err()
	})
	return owners, err
}

// deletedNotDocumentRefusal is the 400 ARTIFACT_KIND_MISMATCH refusing the delete or the restore
// (write names which) of an artifact that is no document of an issue or a project, or nil: a file
// or an image, which is replaced by another upload, and a file of an agent's conversation, which
// names neither an issue nor a project and is never a document.
func deletedNotDocumentRefusal(artifact model.Artifact, write string) error {
	switch {
	case artifact.IssueKey == nil && artifact.Project == "":
		return errorf(apicode.ArtifactKindMismatch,
			"artifact %s (%s) is a file of an agent's conversation; only a document of an issue or a project is %s",
			artifact.Slug, artifact.Name, write)
	case artifact.Kind != "doc":
		return errorf(apicode.ArtifactKindMismatch,
			"artifact %s (%s) is a %s; only a document of an issue or a project is %s",
			artifact.Slug, artifact.Name, artifact.Kind, write)
	}
	return nil
}

// documentNotDeletableRefusal is the 409 ARTIFACT_NOT_DELETABLE refusing the delete of a document
// the issue cannot do without, saying why, or nil: its primary document, the spec, and a
// document that plays a role (documentRoleOf), which Dispatch reads by its role and makes itself.
func documentNotDeletableRefusal(artifact model.Artifact) error {
	reason := ""
	switch role := documentRoleOf(artifact); {
	case artifact.Primary:
		reason = "it is the issue's primary document"
	case role != "":
		reason = "it plays the " + role + " role"
	default:
		return nil
	}
	return errorf(apicode.ArtifactNotDeletable, "artifact %s (%s) is not deletable: %s", artifact.Slug, artifact.Name, reason)
}

// artifactDeletedError is the refusal of a read or a write of the document artifact where its
// delete marked it, and nil where it is live: 410 ARTIFACT_DELETED, whose body carries the mark
// beside the code and the message (artifactDeletedRefusal). Every route that refuses a deleted
// document refuses it here, so each answers it alike.
func artifactDeletedError(artifact model.Artifact) error {
	if artifact.DeletedAt == nil || artifact.DeletedBy == nil {
		return nil
	}
	return &artifactDeletedRefusal{artifact: artifact}
}

// liveArtifact is a read of artifact that answered err, held to a live document: err where the
// read failed, the refusal of a deleted document (artifactDeletedError) where it found one, and the
// artifact otherwise. Each read of a route that reads or writes the document itself wraps its read
// here (loadArtifactForRequest, loadLiveArtifactRowByID, loadAnchorArtifact).
func liveArtifact(artifact model.Artifact, err error) (model.Artifact, error) {
	if err == nil {
		err = artifactDeletedError(artifact)
	}
	if err != nil {
		return model.Artifact{}, err
	}
	return artifact, nil
}

// artifactDeletedRefusal is a request refused for the deleted document artifact, whose mark
// (DeletedAt, DeletedBy) artifactDeletedError holds to be set. writeHandlerError answers it 410
// ARTIFACT_DELETED with its body (body).
type artifactDeletedRefusal struct {
	artifact model.Artifact
}

// artifactDeletedBody is the 410 ARTIFACT_DELETED body: the code, the message, and the mark, who
// deleted the document and when, as the document's row holds it.
type artifactDeletedBody struct {
	Code      string      `json:"code"`
	DeletedAt time.Time   `json:"deleted_at"`
	DeletedBy model.Actor `json:"deleted_by"`
	Error     string      `json:"error"`
}

// Error names the document, who deleted it and when, and the command that brings it back, so a
// client that reads only the message still says all of it.
func (refusal *artifactDeletedRefusal) Error() string {
	by := refusal.artifact.DeletedBy
	return fmt.Sprintf("artifact %s (%s) was deleted by %s %s at %s; dispatch artifact-restore brings it back",
		refusal.artifact.Slug, refusal.artifact.Name, by.Kind, by.ID,
		refusal.artifact.DeletedAt.UTC().Format(time.RFC3339))
}

// body is the refusal as writeHandlerError answers it.
func (refusal *artifactDeletedRefusal) body(code string) artifactDeletedBody {
	return artifactDeletedBody{
		Code: code, DeletedAt: *refusal.artifact.DeletedAt, DeletedBy: refusal.artifact.DeletedBy.Recorded(),
		Error: refusal.Error(),
	}
}
