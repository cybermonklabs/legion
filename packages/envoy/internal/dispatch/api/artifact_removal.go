package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/files"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// removeArtifact answers DELETE /api/v1/artifacts/{id}: the delete of a document or of a file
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

// deleteArtifactAs deletes the artifact the path's {id} names and answers 204 and no body: a
// document of an issue, open or closed, or of a project, written in or not, or a file or an image
// of an issue, open or closed, or of a project, whose delete is deleteFileAs'. Dispatch keeps
// every row of a document - its versions, its edits, its comments, asks, reviews, check results
// and links - and marks the document deleted, with the time and the actor that deleted it, in its
// row of artifact_deletions (deleted_at and deleted_by), so a restore brings the document back
// whole (restoreArtifact). It deletes no row of the document: no artifact, no version, and no row
// of document_search (migration 20261101182447), whose rows no trigger deletes either. A build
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
// The refusals read the row beginDocumentMarkWrite re-read under the owner's lock, before the
// room's lock, so a delete it refuses waits for no lock a room's batch, a compaction or a snapshot
// holds: a file of an agent's conversation, which names neither an issue nor a project and is
// never deleted, 400 ARTIFACT_AGENT_OWNED (conversationFileRefusal), and the issue's primary
// document and a document that plays a role (documentNotDeletableRefusal). A file or an image of
// an issue or a project goes to its own delete there (deleteFileAs), before any of a document's
// steps: it takes no room's lock, withdraws no ask, writes no mark in artifact_deletions,
// announces nothing and closes no room, since a file has no room and no block ask. A decisions
// document the decisions step still owes (decisions_documents(), migration 20261117093337) is
// refused 409 ARTIFACT_NOT_DELETABLE too: the step reads such a document at its next pass whatever
// its mark, so a delete would put the deleted words in the spec, and once the step has converted
// and retired it the delete takes it. A document already deleted is answered 204 there too, with
// nothing written and no event appended: the first delete's mark and event stand.
//
// Every lock a document's delete waits for after the owner's lock waits at most
// artifactRemovalLockTimeout: the room's, and each lock its reads and its writes take. A wait past
// it ends the statement, the transaction rolls back with nothing written, and the route answers as
// it answers any statement that failed. The delete of a file or an image leaves for deleteFileAs
// before that bound is set, so the locks its tombstones and its owed removals take wait with no
// such bound.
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
	// Whether the credential is a person's, for the check of who writes an issue's Verification
	// document that judges a file stored at its slug (deleteFileAs), read before the transaction
	// opens, as the upload reads it (specWriterOf).
	writer := s.specWriterOf(r, actor)
	ctx := r.Context()
	tx, artifact, _, ok := s.beginDocumentMarkWrite(w, r)
	if !ok {
		return
	}
	defer tx.Rollback(ctx)
	if refusal := conversationFileRefusal(artifact); refusal != nil {
		s.writeHandlerError(w, r, refusal)
		return
	}
	if artifact.Kind != "doc" {
		s.deleteFileAs(w, r, tx, writer, artifact, actor)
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

// deleteFileAs is deleteArtifactAs for a file or an image of an issue, open or closed, or of a
// project: the delete of every live version of it, in tx, the transaction beginDocumentMarkWrite
// opened under the owner's lock (the issue's for an issue file; the project's upload lock and then
// the file's own for a project file), the lock every upload of the file takes too, so no version
// is added while it runs. A file is deleted while its newest version is (docs.ArtifactColumns),
// so a file already deleted is answered 204 with nothing written and no event appended, as a
// second delete of a document is: the first delete's tombstones and event stand.
//
// The check of who writes an issue's spec or Verification document judges the delete first, as
// the upload under the file's name judges that upload (refuseSpecWriterOfDocument), for writer,
// the request's writer: a file stored at the slug of an issue's Verification document, before an
// upload of a file under a role's name was refused, is that document to the check
// (specWriterDocumentName), so on an issue Legion runs a session that is no person and no
// architect of the issue or of an issue above it is refused 403 DOCUMENT_WRITER_NOT_ARCHITECT, the
// answer the upload gives it, whether the file is live or deleted. The check reads nothing for any
// other file.
//
// Each live version becomes a tombstone in one statement (queueFileTombstones): its bytes and its
// hash are cleared, and it keeps its number, its size and its type, with the time and the actor
// of the delete. The file's own row is left as it was, with no mark in artifact_deletions, which
// the upload of the release before refuses under. An upload under the file's name from any build
// makes its next version, live, and the file with it. Each distinct hash the
// tombstones cleared is owed a removal from the file store in the same transaction
// (files.QueueOweRemovals), whether or not this process has a store: `backfill-files --restore`
// leaves the objects in the bucket, and an owed removal waits for a process with a store, which
// alone runs the removal pass (files.RemovalPass). The hashes are read in the read phase, under
// the owner's lock, which every writer of a version's hash takes too.
//
// It runs in two phases as the document's delete does (Docs.Join): the reads first, holding no
// transaction id, then one batch of the tombstones, the owed removals and the artifact.removed
// event, and the commit, which publishes the event. The event is appended to the owner
// ownerForArtifact names - the issue's history for an issue file, the file's own events for a
// project file, whose row stays - and its payload is {artifact}, the file as it stood before the
// delete, as a document's delete writes it; its actor and its time are who deleted it and when.
func (s *server) deleteFileAs(w http.ResponseWriter, r *http.Request, tx pgx.Tx, writer specWriter, artifact model.Artifact, actor model.Actor) {
	ctx := r.Context()
	if err := refuseSpecWriterOfDocument(ctx, tx, writer, artifact); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if artifact.DeletedAt != nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	rows, err := tx.Query(ctx, `
		select v.sha256 from artifact_versions v where v.artifact_id = $1 and v.sha256 is not null
			and not exists (select from artifact_version_deletions d where d.version_id = v.id)
	`, artifact.ID)
	if err != nil {
		s.writeHandlerError(w, r, fmt.Errorf("read the hashes of the live versions of %s: %w", artifact.ID, err))
		return
	}
	hashes, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		s.writeHandlerError(w, r, fmt.Errorf("read the hashes of the live versions of %s: %w", artifact.ID, err))
		return
	}
	s.queueFileTombstones(w, r, tx, artifact, actor, nil, hashes)
}

// removeArtifactVersion answers DELETE /api/v1/artifacts/{id}/versions/{number} and DELETE
// /api/v2/artifacts/{id}/versions/{number}, one row the decoder reads the body {actor?} of at
// both: the delete of one version of a file or an image of an issue, open or closed, or of a
// project, which answers 204 and no body. The caller is the delete's (correctionActor, scopeProject
// on its row), and so are the owner's lock and the transaction (beginDocumentMarkWrite), under
// which the file and its version are read.
//
// The refusals, in this order, read the row under that lock: a file of an agent's conversation 400
// ARTIFACT_AGENT_OWNED (conversationFileRefusal); a document's version, live or deleted, 409
// ARTIFACT_VERSION_DOCUMENT, decided by the artifact's kind, so a document whose earlier versions
// hold a file's bytes is refused too; a version of a file stored at the slug of an issue's
// Verification document, by a writer the upload under its name refuses, 403
// DOCUMENT_WRITER_NOT_ARCHITECT (refuseSpecWriterOfDocument, as deleteFileAs judges the whole
// file); a {number} that is no whole number from 1 to 2147483647 400
// INVALID_VERSION (parseVersionNumber); a number the file has no version of 404
// VERSION_NOT_FOUND. A version already deleted is answered 204 with nothing written and no event
// appended, the latest version of a deleted file among them. The latest live version of the file
// is 409 ARTIFACT_VERSION_LATEST, which says to upload a new version first or to delete the whole
// file: a file always shows a live latest version or reads as deleted, and only the whole delete
// (deleteFileAs) deletes it. Any other version becomes a tombstone as the whole delete's do, its
// hash is owed a removal, and one artifact.removed is appended, its payload {artifact, version},
// the file as it stood and the number of the version deleted (queueFileTombstones).
func (s *server) removeArtifactVersion(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.correctionActor(w, r, v2Body[actorInput](r).Actor)
	if !ok {
		return
	}
	writer := s.specWriterOf(r, actor)
	ctx := r.Context()
	tx, artifact, _, ok := s.beginDocumentMarkWrite(w, r)
	if !ok {
		return
	}
	defer tx.Rollback(ctx)
	if refusal := conversationFileRefusal(artifact); refusal != nil {
		s.writeHandlerError(w, r, refusal)
		return
	}
	if artifact.Kind == "doc" {
		writeError(w, r, apicode.ArtifactVersionDocument, fmt.Sprintf(
			"artifact %s (%s) is a document, whose versions are its history: only a version of a file or an image is deleted alone",
			artifact.Slug, artifact.Name))
		return
	}
	if err := refuseSpecWriterOfDocument(ctx, tx, writer, artifact); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	number, valid := parseVersionNumber(r.PathValue("number"))
	if !valid {
		writeError(w, r, apicode.InvalidVersion, fmt.Sprintf("version number must be from 1 to %d", maxIntegerColumn))
		return
	}
	var deleted, latest bool
	var sha *string
	err := tx.QueryRow(ctx, versionDeleteRead, artifact.ID, number).Scan(&deleted, &latest, &sha)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		writeError(w, r, apicode.VersionNotFound, fmt.Sprintf("%s has no version %d", artifact.Name, number))
		return
	case err != nil:
		s.writeHandlerError(w, r, fmt.Errorf("read version %d of %s: %w", number, artifact.ID, err))
		return
	case deleted:
		w.WriteHeader(http.StatusNoContent)
		return
	case latest:
		writeError(w, r, apicode.ArtifactVersionLatest, fmt.Sprintf(
			"version %d is the latest live version of %s: upload a new version first, or delete the whole file", number, artifact.Name))
		return
	}
	var hashes []string
	if sha != nil {
		hashes = []string{*sha}
	}
	s.queueFileTombstones(w, r, tx, artifact, actor, &number, hashes)
}

// versionDeleteRead reads version $2 of the file $1 under the owner's lock: whether a delete took
// it, whether it is the file's latest live version (no live version with a higher number), and
// the hash its bytes are stored under, null for a deleted version and for one stored before
// versions recorded their hash.
const versionDeleteRead = `
	select exists (select from artifact_version_deletions d where d.version_id = v.id),
	       not exists (select from artifact_versions later
	                   where later.artifact_id = v.artifact_id and later.number > v.number
	                     and not exists (select from artifact_version_deletions d where d.version_id = later.id)),
	       v.sha256
	from artifact_versions v where v.artifact_id = $1 and v.number = $2`

// fileTombstonesClear and fileTombstonesMark are the two halves of one statement that makes a
// tombstone of each live version of the file $1, by the actor $2 (its JSON) at the transaction's
// time: the update clears each version's bytes and hash, and the insert writes each cleared
// version's row of artifact_version_deletions (migration 20261213072232). One statement leaves no
// snapshot that sees a mark beside bytes or a hash, or a cleared version with no mark. The update
// takes each version's row lock before the mark is written, so an earlier build's restore of the
// row waits for the delete's commit, and its trigger then reads the committed mark and refuses it.
// A version already marked is passed over, so it keeps its first mark, and the mark's primary key
// holds each version to one.
const fileTombstonesClear = `
	with cleared as (
		update artifact_versions v set content = null, sha256 = null
		where v.artifact_id = $1
			and not exists (select from artifact_version_deletions d where d.version_id = v.id)`

const fileTombstonesMark = `
		returning v.id
	)
	insert into artifact_version_deletions (version_id, deleted_at, deleted_by)
	select id, now(), $2::jsonb from cleared`

// fileTombstonesWrite is the delete of the whole file: a tombstone of each of its live versions.
const fileTombstonesWrite = fileTombstonesClear + fileTombstonesMark

// versionTombstoneWrite is fileTombstonesWrite of the live version numbered $3 alone: the delete
// of one version.
const versionTombstoneWrite = fileTombstonesClear + ` and v.number = $3` + fileTombstonesMark

// queueFileTombstones is the write phase of the delete of a file (version nil: every live version
// of it, fileTombstonesWrite) or of one version (the number version points at,
// versionTombstoneWrite), and its answer: in tx, which holds the owner's lock, joined to a ledger,
// the tombstone of each version it deletes, the owed removal of each hash in hashes, the hashes
// those versions held (files.QueueOweRemovals), and the artifact.removed event, appended to the
// file's owner, its payload {artifact} for the whole file and {artifact, version} for one version;
// then the commit, the event's publication and 204.
func (s *server) queueFileTombstones(
	w http.ResponseWriter, r *http.Request, tx pgx.Tx, artifact model.Artifact, actor model.Actor, version *int,
	hashes []string,
) {
	ctx := r.Context()
	_, ledger := s.deps.Docs.Join(ctx, tx)
	defer ledger.Discard()
	deletedBy, err := encodeJSON(actor)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	write, args := fileTombstonesWrite, []any{artifact.ID, deletedBy}
	payload := map[string]any{"artifact": artifact}
	if version != nil {
		write, args = versionTombstoneWrite, append(args, *version)
		payload["version"] = *version
	}
	if err := queueExec(ledger, write, args...); err != nil {
		s.writeHandlerError(w, r, fmt.Errorf("delete the versions of the file %s: %w", artifact.ID, err))
		return
	}
	if err := files.QueueOweRemovals(hashes, func(sql string, args ...any) error {
		return queueExec(ledger, sql, args...)
	}); err != nil {
		s.writeHandlerError(w, r, fmt.Errorf("owe the removal of the objects of the file %s: %w", artifact.ID, err))
		return
	}
	removed, err := s.queueEvent(ledger, ownerForArtifact(artifact).event("artifact.removed", actor, payload))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := ledger.Commit(ctx); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.publish(ctx, appendedEvents(removed)...)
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
// turn for that lock, and its holder writes and commits. It is five seconds, the bound the store's
// rename pass gives a statement that waits on a row a request holds (repoRenameLockTimeout) and
// the migration runner gives every migration (pgmigrate.LockTimeout), and not the 200 ms of a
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
// reads it. The caller and the locks and their order (owner's lock, then the document's room) are
// the delete's (deleteArtifactAs). A file, an image and a file of an agent's conversation are
// refused (deletedNotDocumentRefusal): a file's delete cannot be undone. A live document is
// answered as it stands, with nothing written and no event appended, from the row read under the
// owner's lock and before the room's.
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
	if refusal := deletedNotDocumentRefusal(artifact); refusal != nil {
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

// beginDocumentMarkWrite is beginArtifactWrite without the closed issue's refusal and without
// the deleted document's, for the two writes of a document's deleted mark alone, the delete and
// the restore: a document of a closed issue is deleted and restored as an open one's is, the
// mark adds no work to the issue, and each write reads the mark it finds itself (a second delete,
// the restore of a live document). It takes the owner's locks beginArtifactWrite takes, in its
// order, and answers the row it re-read under them and whether its issue is open, true for a
// project document, which decides what the restore makes of the asks its delete withdrew.
func (s *server) beginDocumentMarkWrite(w http.ResponseWriter, r *http.Request) (pgx.Tx, model.Artifact, bool, bool) {
	tx, artifact, _, open, ok := s.openArtifactWrite(w, r, true)
	return tx, artifact, open, ok
}

// deletedNotDocumentRefusal is the 400 ARTIFACT_KIND_MISMATCH refusing the restore of an artifact
// that is no document of an issue or a project, or nil: a file or an image, deleted or live, whose
// delete cannot be undone and which an upload under its name makes live again, and a file of an
// agent's conversation, which names neither an issue nor a project and is never a document. The
// delete takes a file and an image (deleteFileAs) and refuses a conversation's file itself
// (conversationFileRefusal), so this refusal is the restore's alone.
func deletedNotDocumentRefusal(artifact model.Artifact) error {
	switch {
	case artifact.IssueKey == nil && artifact.Project == "":
		return errorf(apicode.ArtifactKindMismatch,
			"artifact %s (%s) is a file of an agent's conversation; only a document of an issue or a project is restored",
			artifact.Slug, artifact.Name)
	case artifact.Kind != "doc":
		return errorf(apicode.ArtifactKindMismatch,
			"artifact %s (%s) is a %s; only a document of an issue or a project is restored",
			artifact.Slug, artifact.Name, artifact.Kind)
	}
	return nil
}

// conversationFileRefusal is the 400 ARTIFACT_AGENT_OWNED refusing the delete of a file of an
// agent's conversation, or of one of its versions, or nil for an artifact of an issue or a
// project: a conversation's file names neither an issue nor a project, and only a file or an
// image of one of those is deleted.
func conversationFileRefusal(artifact model.Artifact) error {
	if artifact.IssueKey != nil || artifact.Project != "" {
		return nil
	}
	return errorf(apicode.ArtifactAgentOwned,
		"artifact %s (%s) belongs to agent %s's conversation, whose files are never deleted: only a file or an image of an issue or a project is deleted",
		artifact.Slug, artifact.Name, deref(artifact.SessionID))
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

// artifactDeletedError is the refusal of a read or a write of a document its delete marked, and
// nil where it is live or is no document: 410 ARTIFACT_DELETED, whose body carries the mark beside
// the code and the message (artifactDeletedRefusal). Every route that refuses a deleted document
// refuses it here, so each answers it alike. It refuses a row of kind doc alone: a file's or an
// image's mark, which docs.ArtifactColumns reads from its newest version, is fileDeletedError's,
// which a route calls after its own refusals, since a deleted file gets each refusal a live file
// gets (NOT_DOCUMENT, ARTIFACT_LINKED, ARTIFACT_AGENT_OWNED, a scope). So liveArtifact and every
// route that refuses a deleted document before anything else let a deleted file through to those
// refusals, and the upload under a deleted file's name (refuseUploadBeforeItsObject, storeArtifact)
// is taken, as its next version. A caller that reads a row's mark by hand names the kind it read.
func artifactDeletedError(artifact model.Artifact) error {
	if artifact.Kind != "doc" || artifact.DeletedAt == nil || artifact.DeletedBy == nil {
		return nil
	}
	return &artifactDeletedRefusal{artifact: artifact}
}

// fileDeletedError is the refusal of a read or a write of a file or an image, of an issue or a
// project, whose delete took every version (deleteFileAs), and nil where it is live or is no file:
// 410 ARTIFACT_DELETED with the mark its newest version holds, which docs.ArtifactColumns read
// into the artifact, and a message that names no restore, since a file's delete cannot be undone
// (artifactDeletedRefusal). A route on which a live file gets a success calls it after that
// route's own refusals.
func fileDeletedError(artifact model.Artifact) error {
	if (artifact.Kind != "file" && artifact.Kind != "image") || artifact.DeletedAt == nil || artifact.DeletedBy == nil {
		return nil
	}
	return &artifactDeletedRefusal{artifact: artifact}
}

// fileVersionDeletedError is the refusal of a read of version, one version of the file or image
// artifact that a delete took (removeArtifactVersion, or the delete of the whole file), and nil
// where the version is live: 410 ARTIFACT_DELETED with the version's own mark (version.DeletedAt,
// version.DeletedBy, which versionColumns reads) and its number beside it (artifactDeletedRefusal).
// A route keyed by a version refuses it so whether the file is live or deleted.
func fileVersionDeletedError(artifact model.Artifact, version model.Version) error {
	if version.DeletedAt == nil || version.DeletedBy == nil {
		return nil
	}
	return &artifactDeletedRefusal{artifact: artifact, version: &version}
}

// versionMarks is the file's mark and its version's own that a read of one version of a file or
// an image finds for a racing delete (serveArtifactVersion): the file's deleted_at and deleted_by,
// as every read of an artifact row reads them (model.ArtifactMarkOf), and the version's. It is one
// value, so no call hands one mark for the other.
type versionMarks struct {
	fileDeletedAt, deletedAt *time.Time
	fileDeletedBy, deletedBy []byte
}

// versionMarksRead is the end of a statement that reads versionMarks of version $2 of the artifact
// $1, its four columns last: fileVersionBytesRead and refuseVersionDeletedSince each select it,
// and scan those columns where versionMarks.after puts them.
var versionMarksRead = model.ArtifactMarkOf("a", "deleted_at") + `, ` + model.ArtifactMarkOf("a", "deleted_by") + `,
	       vd.deleted_at, vd.deleted_by
	from artifact_versions v
	join artifacts a on a.id = v.artifact_id
	left join artifact_version_deletions vd on vd.version_id = v.id
	where v.artifact_id = $1 and v.number = $2`

// after is the destinations of a scan of a statement that ends with versionMarksRead: dest, for
// the columns the statement selects before it, then the four columns of m, in their order.
func (m *versionMarks) after(dest ...any) []any {
	return append(dest, &m.fileDeletedAt, &m.fileDeletedBy, &m.deletedAt, &m.deletedBy)
}

// deletedVersionRefusal is fileDeletedError where the file's mark is set, else
// fileVersionDeletedError of version number where the version's mark is set, else nil, given the
// marks a version-bytes read or re-read found for a racing delete (serveArtifactVersion).
func deletedVersionRefusal(artifact model.Artifact, number int, marks versionMarks) error {
	fileAt, fileBy, err := model.DeletedPostMark(marks.fileDeletedAt, marks.fileDeletedBy)
	if err != nil {
		return fmt.Errorf("decode the actor that deleted %s: %w", artifact.ID, err)
	}
	artifact.DeletedAt, artifact.DeletedBy = fileAt, fileBy
	if refusal := fileDeletedError(artifact); refusal != nil {
		return refusal
	}
	at, by, err := model.DeletedPostMark(marks.deletedAt, marks.deletedBy)
	if err != nil {
		return fmt.Errorf("decode the actor that deleted version %d of %s: %w", number, artifact.ID, err)
	}
	return fileVersionDeletedError(artifact, model.Version{Number: number, DeletedAt: at, DeletedBy: by})
}

// liveArtifact is a read of artifact that answered err, held to a live document: err where the
// read failed, the refusal of a deleted document (artifactDeletedError) where it found one, and the
// artifact otherwise, a deleted file among them. Each read of a route that reads or writes the
// document itself wraps its read here (loadArtifactForRequest, loadLiveArtifactRowByID,
// loadAnchorArtifact).
func liveArtifact(artifact model.Artifact, err error) (model.Artifact, error) {
	if err == nil {
		err = artifactDeletedError(artifact)
	}
	if err != nil {
		return model.Artifact{}, err
	}
	return artifact, nil
}

// liveFile is a read of artifact that answered err, held to a live file: err where the read
// failed, the refusal of a file or an image whose delete took every version (fileDeletedError)
// where it found one, and the artifact otherwise, a document among them. A route on which a live
// file gets a success wraps its read here after the read's own refusals, a deleted document's
// among them (getArtifact, getDocumentRead, putDocumentRead, listArtifactReviews, getArtifactV2,
// listArtifactReviewsV2, listArtifactVersionsV2, requireMarkTarget).
func liveFile(artifact model.Artifact, err error) (model.Artifact, error) {
	if err == nil {
		err = fileDeletedError(artifact)
	}
	if err != nil {
		return model.Artifact{}, err
	}
	return artifact, nil
}

// artifactDeletedRefusal is a request refused for a deleted artifact or a deleted version of one:
// a document its delete marked (artifactDeletedError) or a file or an image whose delete took
// every version (fileDeletedError), whose mark (DeletedAt, DeletedBy) each holds to be set, or one
// version a delete took (fileVersionDeletedError), whose own mark it holds to be set.
// writeHandlerError answers it 410 ARTIFACT_DELETED with its body (body).
type artifactDeletedRefusal struct {
	artifact model.Artifact
	// version is the deleted version the request named, nil where the refusal is of the whole
	// artifact.
	version *model.Version
}

// artifactDeletedBody is the 410 ARTIFACT_DELETED body: the code, the message, and the mark, who
// deleted the artifact or the version and when, as its row holds it, and the version's number
// where the refusal is of one version.
type artifactDeletedBody struct {
	Code      string      `json:"code"`
	DeletedAt time.Time   `json:"deleted_at"`
	DeletedBy model.Actor `json:"deleted_by"`
	Error     string      `json:"error"`
	Version   *int        `json:"version,omitempty"`
}

// mark is when the refused artifact or version was deleted, and by whom.
func (refusal *artifactDeletedRefusal) mark() (time.Time, model.Actor) {
	if refusal.version != nil {
		return *refusal.version.DeletedAt, *refusal.version.DeletedBy
	}
	return *refusal.artifact.DeletedAt, *refusal.artifact.DeletedBy
}

// Error names what was deleted, who deleted it and when, so a client that reads only the message
// still says all of it: a version as `Version <N> of <name> was deleted by <actor> at <time>.`, a
// file as `<name> was deleted by <actor> at <time>.`, neither naming a way back, since the delete
// of a file or a version cannot be undone, and a document with its slug and the command that
// brings it back. The actor is its kind and its id (`session ses-1`, `user alice`), the time RFC
// 3339 in UTC.
func (refusal *artifactDeletedRefusal) Error() string {
	at, by := refusal.mark()
	actor, when := by.Kind+" "+by.ID, at.UTC().Format(time.RFC3339)
	switch {
	case refusal.version != nil:
		return fmt.Sprintf("Version %d of %s was deleted by %s at %s.", refusal.version.Number, refusal.artifact.Name, actor, when)
	case refusal.artifact.Kind != "doc":
		return fmt.Sprintf("%s was deleted by %s at %s.", refusal.artifact.Name, actor, when)
	}
	return fmt.Sprintf("artifact %s (%s) was deleted by %s at %s; dispatch artifact-restore brings it back",
		refusal.artifact.Slug, refusal.artifact.Name, actor, when)
}

// body is the refusal as writeHandlerError answers it.
func (refusal *artifactDeletedRefusal) body(code string) artifactDeletedBody {
	at, by := refusal.mark()
	body := artifactDeletedBody{Code: code, DeletedAt: at, DeletedBy: by.Recorded(), Error: refusal.Error()}
	if refusal.version != nil {
		body.Version = &refusal.version.Number
	}
	return body
}
