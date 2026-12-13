package api

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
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
// It takes two locks, in the order docs/persistence.go states: the owner's lock
// (beginDocumentMarkWrite: the issue's for an issue document; the project's upload lock and then
// the document's own for a project document), then the document's room (docs.LockDocumentRoom),
// the lock every durable write of the document takes, so the mark commits between two of the
// room's writes and never inside one. A room's own writers take no owner lock, so this joins no
// lock cycle.
//
// The refusals the row alone answers read the row beginDocumentMarkWrite re-read under the owner's
// lock, and the hold reads them before it waits for the room's lock (deleteHold), so a delete they
// refuse waits for no lock a room's batch, a compaction or a snapshot holds: a file, an image and a
// file of an agent's conversation, which are no document (deletedNotDocumentRefusal), and the
// issue's primary document and a document that plays a role (documentNotDeletableRefusal). A
// document already deleted holds no room either and is answered 204, with nothing written and no
// event appended: the first delete's mark and event stand. A decisions document the decisions step
// still owes (decisions_documents(), migration 20261117093337) is refused 409
// ARTIFACT_NOT_DELETABLE too, once its transaction has begun: the step reads such a document at
// its next pass whatever its mark, so a delete would put the deleted words in the spec, and once
// the step has converted and retired it the delete takes it.
//
// The locks after the owner's are held before the transaction begins too (deleteHold): the room
// for at most artifactRemovalLockWait, and for a project document the project's copy lock after
// it, so the delete waits for neither inside its transaction. Every lock it waits for inside its
// transaction waits at most artifactRemovalLockTimeout: each lock its reads and its writes take. A
// wait past either bound ends the wait with lock_not_available (55P03), the transaction rolls back
// with nothing written, and the route answers as it answers any statement that failed.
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
	tx, artifact, _, ok := s.beginDocumentMarkWrite(w, r, deleteHold)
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
	// From here on each lock the delete waits for waits at most artifactRemovalLockTimeout; the
	// owner's lock, the room's and a project document's copy lock were held before the transaction
	// began (deleteHold).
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

// artifactRemovalLockTimeout bounds each lock wait of a document's delete inside its transaction,
// which holds the owner's lock, the document's room and a project document's copy lock from before
// it began (deleteHold): the rows its reads and its writes take. Every comment, ask and upload of
// the issue queues behind that owner lock, so a delete that meets a lock it cannot take gives up
// rather than hold them for as long as the lock's holder lives: Postgres ends the waiting
// statement with lock_not_available (55P03), the transaction rolls back with nothing written, and
// the route answers 500 INTERNAL, as it answers any statement that failed (writeHandlerError). The
// document stands as it was, and the delete sent again once the holder lets go deletes it.
//
// The owner's lock is waited for outside the transaction, in tries (store.Pool.BeginHolding), and
// unbounded, as every writer of the issue waits its turn for it. The room's lock is waited for
// after it, outside the transaction too, for at most artifactRemovalLockWait: the delete waits on
// purpose for a room's own writer - a batch of browser updates, a compaction, a snapshot - to let
// the room's lock go, so that the mark commits between two of the room's writes, but no longer
// than a wait inside would, since it holds the owner meanwhile. It is five seconds, the bound the
// migration runner gives every migration (pgmigrate.LockTimeout), and not the 200 ms of a search's
// progress read (embeddingProjectKeysFilledLockWait), whose answer that search can do without:
// 200 ms would refuse a delete behind any room writer that ran longer.
const artifactRemovalLockTimeout = `set local lock_timeout = '5s'`

// artifactRemovalLockWait is artifactRemovalLockTimeout's bound, for the room's lock the delete
// holds before its transaction begins (store.HoldStep.Within): a wait past it ends with the
// lock_not_available error (55P03) the statement inside would end with, and the route answers it
// as it answers that statement's.
const artifactRemovalLockWait = 5 * time.Second

// deleteHold is the locks a delete takes after the owner's, held before its transaction begins
// (beginDocumentMarkWrite), in the order the delete takes them: the document's room, for at most
// artifactRemovalLockWait, and for a project document then the project's copy lock, which the
// withdrawal of the document's open block asks takes after the room (withdrawDocumentAsks,
// docs.ProjectCopiesKey), the order a settlement takes the two in. An artifact that is no document
// (deletedNotDocumentRefusal) holds the owner alone. Whether the delete writes is read once the
// owner is held (heldRowEnds), not from the row read before it, since a restore can land between
// the two reads: a row that refuses the delete (documentNotDeletableRefusal) or reads deleted ends
// the hold at the owner, so the transaction answers it before any room wait.
func deleteHold(artifact model.Artifact) []store.HoldStep {
	if deletedNotDocumentRefusal(artifact, "deleted") != nil {
		return nil
	}
	steps := []store.HoldStep{
		heldRowEnds(artifact.ID, func(locked model.Artifact) bool {
			return locked.DeletedAt != nil || documentNotDeletableRefusal(locked) != nil
		}),
		store.HoldKeys(store.RoomKey(artifact.ID)).Within(artifactRemovalLockWait),
	}
	if artifact.IssueKey == nil {
		steps = append(steps, store.HoldKeys(docs.ProjectCopiesKey(artifact.Project)))
	}
	return steps
}

// heldRowEnds is the step after the owner's of a hold whose later locks only a write of the
// artifact id needs: it reads the artifact's row on the hold's connection, which holds the owner,
// so it reads the row the transaction then reads under that lock, and ends the hold at the owner
// (store.ErrHoldEnds) where ends says the transaction writes nothing, or where no row reads, which
// the transaction's own read then answers.
func heldRowEnds(id string, ends func(model.Artifact) bool) store.HoldStep {
	return store.HoldKeys().Then(func(ctx context.Context, q store.Queryer) error {
		locked, err := scanArtifactOrNotFound(q.QueryRow(ctx, `select `+docs.ArtifactColumns+`
			from artifacts`+docs.ArtifactDeletionJoin+` where id = $1`, id))
		if err != nil || ends(locked) {
			return store.ErrHoldEnds
		}
		return nil
	})
}

// restoreArtifact answers POST /api/v1/artifacts/{id}/restores and POST
// /api/v2/artifacts/{id}/restores, one row the decoder reads the body {actor?} of at both: the
// restore of a deleted document, which clears its mark, opens the asks its delete withdrew, arms
// the settlement the document owes, appends artifact.restored with {artifact}, the document's row
// as the restore leaves it with no versions and no approval, the shape artifact.removed carries,
// and answers that document with its versions and its approval, as GET /api/v1/artifacts/{id}
// reads it. The caller and the refusal of a file, an image and a file of an agent's conversation
// are the delete's (deleteArtifactAs). A live document is answered as it stands, with nothing
// written and no event appended, from the row read under the owner's lock.
//
// Its locks are held before its transaction begins, in the order it takes them: the owner's
// (beginDocumentMarkWrite), then the flush of the other processes' rooms of the document, its
// writer slot, its room and the lock of the list of terms a carry of its approval is judged
// against (docs.LiveWriteReservation), so the write of the document's asks and the restore's own
// take of the room's lock find them held. An artifact that is no document holds the owner alone,
// and a document that reads live once the owner is held ends the hold there (heldRowEnds).
//
// It runs in two phases as the delete does. The clear of the mark is the first write it queues,
// so every write after it in the batch reads the document live. The asks its delete withdrew
// (document_deleted) open on an open issue and for a project document, as the issue's reopen
// opens the asks its close withdrew, and become withdrawn on a closed issue, for its reopen
// (restoreDocumentAsks); no other ask moves. The document's blocks are written as those asks now
// stand in the read phase (docs.Service.WriteDocumentAskStates), through the writer slot and the
// room the restore holds, the flush of the other processes' rooms already made before them. A room
// that a browser held open across the delete, which this process has not closed yet, is behind the
// document's count of deletes, which the restore leaves as it is: the write reads the document
// from the store and stores nothing of that room, which the gate would refuse while the row, with
// its clear still queued, reads deleted (docs.Service.readFork), and the restore answers as it
// does for any other room. The room's lock follows, re-entered where the hold took it. Then the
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
	id, err := parseArtifactID(r.PathValue("id"))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	reservation := s.deps.Docs.ReserveLiveWrite(id)
	defer reservation.Release()
	reserved, err := reservation.Steps(ctx)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	tx, artifact, open, ok := s.beginDocumentMarkWrite(w, r, func(artifact model.Artifact) []store.HoldStep {
		if deletedNotDocumentRefusal(artifact, "restored") != nil {
			return nil
		}
		live := func(locked model.Artifact) bool { return locked.DeletedAt == nil }
		return append([]store.HoldStep{heldRowEnds(artifact.ID, live)}, reserved...)
	})
	if !ok {
		return
	}
	defer tx.Rollback(ctx)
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
	documentCtx, ledger := s.deps.Docs.Join(reservation.Context(ctx), tx)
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

// beginDocumentMarkWrite is beginArtifactWrite without the closed issue's refusal and without
// the deleted document's, for the two writes of a document's deleted mark alone, the delete and
// the restore: a document of a closed issue is deleted and restored as an open one's is, the
// mark adds no work to the issue, and each write reads the mark it finds itself (a second delete,
// the restore of a live document). It takes the owner's locks beginArtifactWrite takes, in its
// order, then those then names, and answers the row it re-read under them and whether its issue
// is open, true for a project document, which decides what the restore makes of the asks its
// delete withdrew.
func (s *server) beginDocumentMarkWrite(w http.ResponseWriter, r *http.Request, then ...func(model.Artifact) []store.HoldStep) (pgx.Tx, model.Artifact, bool, bool) {
	tx, artifact, _, open, ok := s.openArtifactWrite(w, r, true, then...)
	return tx, artifact, open, ok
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
