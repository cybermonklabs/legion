package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// artifactRemovalLockWait bounds the removal's wait for the document's room, which it holds before
// its transaction begins, after the issue's owner lock (removalRoomHold, store.HoldStep.Within).
// Every comment, ask and upload of the issue queues behind that owner lock, so a removal that meets
// a room it cannot take gives up rather than hold them for as long as the room's holder lives: the
// wait ends with lock_not_available (55P03) before any transaction has begun, and the route
// answers 500 INTERNAL, as it answers any statement that failed (writeHandlerError). The document
// stands as it was, and the removal sent again once the holder lets go removes it.
//
// The owner's lock is waited for before it, outside the transaction too and unbounded, as every
// writer of the issue waits its turn for it. The removal waits on purpose for a room's own writer
// - a batch of browser updates, a compaction, a snapshot - to let the room's lock go, so that it
// reads what that writer stored and refuses (artifactIsUntouched). It is five seconds, the bound
// legion-envoy-v36.7.0's lock_timeout gives that wait inside its transaction, and not a try like a
// search's progress read (embeddingProjectKeysFilledLockWait), whose answer that search can do
// without: a try would refuse a removal behind any room writer at all.
const artifactRemovalLockWait = 5 * time.Second

// removalRoomHold is the room's lock of a removal whose row passes the refusals the row alone
// answers (artifactRowIsUntouched), held before its transaction begins after the owner's lock
// (beginRemovalWrite), in the order the removal takes the two, for at most artifactRemovalLockWait.
// A removal that row refuses takes no room lock and waits for no room writer. Once the owner is
// held the hold reads the issue and the row again, as the transaction then reads them under that
// lock, and a closed issue, a row that now refuses, or a document a database holds marked deleted
// ends the hold at the owner (store.ErrHoldEnds): the transaction answers each of them before any
// room wait, as legion-envoy-v36.7.0 answers them before its room lock.
func removalRoomHold(artifact model.Artifact) []store.HoldStep {
	if artifactRowIsUntouched(artifact) != nil || artifact.IssueKey == nil {
		return nil
	}
	key := *artifact.IssueKey
	return []store.HoldStep{
		store.HoldKeys().Then(func(ctx context.Context, q store.Queryer) error {
			if _, open, err := ownerStatus(ctx, issueOwner(key), pooledOwnerRead(q), readsDeleted); err != nil || !open {
				return store.ErrHoldEnds
			}
			locked, err := scanArtifactOrNotFound(q.QueryRow(ctx, `select `+docs.ArtifactColumns+`
				from artifacts`+docs.ArtifactDeletionJoin+` where id = $1`, artifact.ID))
			if err != nil || locked.DeletedAt != nil || artifactRowIsUntouched(locked) != nil {
				return store.ErrHoldEnds
			}
			return nil
		}),
		store.HoldKeys(store.RoomKey(artifact.ID)).Within(artifactRemovalLockWait),
	}
}

// restoreArtifact answers POST /api/v1/artifacts/{id}/restores and POST
// /api/v2/artifacts/{id}/restores, one row at both: Dispatch restores no document, so every
// restore of a document is refused 409 RESTORE_NOT_AVAILABLE and writes nothing
// (restoreNotAvailable), a live document's and one a database already holds marked deleted alike.
// A restore would bring a deleted document back for a page of legion-envoy-v36.7.0 or v37.0.0,
// which holds no count of a document's deletes, to send it the edits typed before or during the
// delete. It is a lookup and holds no write path: it reads the document's row and takes no lock.
// The caller and the path are answered first, as the restore of the marked delete answered them:
// the body's actor and the credential (correctionActor: no credential, a read-only token, a
// session the body does not name), a token that does not cover a private project 403
// PROJECT_SCOPE (the route's project scope), an id Dispatch does not hold 404 ARTIFACT_NOT_FOUND
// (loadArtifactRowByID), a document of a project the caller does not read among them, so the
// refusals of the caller before it are a missing id's too, and a file, an image and a file of an
// agent's conversation 400 ARTIFACT_KIND_MISMATCH (deletedNotDocumentRefusal).
func (s *server) restoreArtifact(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.correctionActor(w, r, v2Body[actorInput](r).Actor); !ok {
		return
	}
	artifact, err := loadArtifactRowByID(r.Context(), s.deps.Store.Pool, r.PathValue("id"))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if refusal := deletedNotDocumentRefusal(artifact); refusal != nil {
		s.writeHandlerError(w, r, refusal)
		return
	}
	s.writeHandlerError(w, r, restoreNotAvailable(artifact))
}

// beginRemovalWrite is beginArtifactWrite without the closed issue's refusal and without the
// deleted document's, for the removal of an untouched document (removeArtifact), which answers a
// document a database already holds marked deleted 204 before it refuses a closed issue's: it holds
// the owner's locks beginArtifactWrite holds, in its order, and then the document's room
// (removalRoomHold), before its transaction begins, and answers the row it re-read under them and
// whether its issue is open, true for a project document.
func (s *server) beginRemovalWrite(w http.ResponseWriter, r *http.Request) (pgx.Tx, model.Artifact, bool, bool) {
	tx, artifact, _, open, ok := s.openArtifactWrite(w, r, true, removalRoomHold)
	return tx, artifact, open, ok
}

// deletedNotDocumentRefusal is the 400 ARTIFACT_KIND_MISMATCH refusing the restore of an artifact
// that is no document of an issue or a project, or nil: a file or an image, which is replaced by
// another upload, and a file of an agent's conversation, which names neither an issue nor a project
// and is never a document.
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

// artifactDeletedError is the refusal of a read or a write of the document artifact where a delete
// of an earlier build marked it, and nil where it is live: 410 ARTIFACT_DELETED, whose body carries
// the mark beside the code and the message (artifactDeletedRefusal). No route of this build marks a
// document, but a database a build of the marked delete served can hold marked documents, and
// every route that refuses one refuses it here, so each answers it alike.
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

// Error names the document, who deleted it and when, and that this Dispatch does not restore it,
// so a client that reads only the message still says all of it and is offered no restore that
// would be refused (restoreNotAvailable).
func (refusal *artifactDeletedRefusal) Error() string {
	by := refusal.artifact.DeletedBy
	return fmt.Sprintf("artifact %s (%s) was deleted by %s %s at %s; this Dispatch does not restore documents yet",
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

// removeArtifact answers DELETE /api/v1/artifacts/{id} and DELETE /api/v2/artifacts/{id}: it
// removes a document of an open issue that is still untouched, one made by typing a title and never
// written in, whole, as legion-envoy-v36.7.0 removes it, and writes no delete mark. It answers 204
// and no body. A page or a client of that release, and a server of it rolling beside this one or
// brought back after it, meets the outcomes it always met: no document is marked, so a rollback
// brings none back, and nothing a person wrote is removed.
//
// Only a person removes a document: a credential without the person scope is refused 403
// OAUTH_SCOPE_REQUIRED before anything is read (actingPerson), an id that names nothing among
// them. A document of a project the caller does not read is answered as an id no document has,
// 404 ARTIFACT_NOT_FOUND before any lock is taken (withinSeenDocument, through beginRemovalWrite's
// read by id). A document a database already holds marked deleted, which no route of this build
// writes and a database a build that wrote the mark served can hold, is answered 204 with nothing
// written: its mark and its count stand. Then the refusals the release before the mark answered, in
// its order: a closed issue's document, 409 ISSUE_CLOSED (refuseClosed); what the row alone answers
// (artifactRowIsUntouched); and what the document holds (artifactIsUntouched).
//
// It takes two locks: the owner's lock, as the title correction does (renameArtifact), so a
// correction and a removal of one owner cannot each miss the other, and then the document's room
// (docs.LockDocumentRoom), which is the lock a durable write of the document takes. In that order,
// which is the one docs/persistence.go states: the owner's lock first, then the room, as a
// settlement takes them, and a room's own writers take no owner lock, so this joins no lock cycle.
// Both are held before its transaction begins (beginRemovalWrite, removalRoomHold), so it waits for
// them outside it, the room for at most artifactRemovalLockWait while it holds the owner. After
// both it writes the document's node, whose every writer takes the owner's lock first.
//
// Inside its transaction it waits for no lock another process can hold. Each delete of what the
// document leaves - the rows no key ties to the artifact row, the reference rows, and the artifact
// row in one statement with the rows of the keys that would refuse its delete, the cascades of the
// keys that cascade and the checks that delete runs (removeArtifactRow) - is a try that names its
// row (store.WriteBatch.QueueTry, or store.TryWrite for the artifact row, lock_timeout 1 ms; the
// rows no key ties to the artifact row and the reference rows are one run of tries in one batch,
// which shares one bound and one restore, so their ten deletes add two statements to the
// transaction, not twenty): a row another transaction holds without the owner's lock or the
// room's, a queue's drain or an indexer, refuses it at once, the transaction rolls back with
// nothing removed, and the removal logs rowsHeldRewrite with writer artifact-removal and the
// document's id as owner, waits for that row outside any transaction
// (store.Pool.WaitForRefusedTry), and removes again. Each read of the untouched test is a try too
// (artifactIsUntouched, store.TryRow), which a table another transaction holds in access exclusive
// mode, as a migration does, refuses the same way. Those waits share artifactRemovalLockWait, the
// bound legion-envoy-v36.7.0's lock_timeout gives them inside its transaction: past it the removal
// answers 500 INTERNAL with the document standing, as that release answers. Its other writes - the
// document's node, each lens on it, the issue's row its event advances - are ones every writer
// makes under the issue's owner lock, which the removal holds.
//
// What the document holds needs the room's lock and is read under it (artifactIsUntouched),
// inside this transaction and from the row this transaction re-read: a version written, an edit
// typed, or a comment, ask, review, approval request, check result, read mark or link left
// between the request and the lock refuses the removal rather than being deleted with the
// document. An append of another process either committed before the room's lock was taken,
// which refuses the removal, or waits for this transaction and then meets the row that has gone.
//
// The rows go in one transaction: first the rows the artifact's own delete would leave behind
// (artifactRemovalClears) and the reference rows package refs keeps for the document
// (refs.ForgetDocument); then the document's node, stated gone with each changed_by_run it states
// now retracted; then the artifact row, with the rows that would refuse its delete
// (removeArtifactRow), which cascades the keys that do cascade, its row of artifact_deletions among
// them; then every lens on the document that the delete left stale, with all that stands under
// each. The artifact.removed event is appended after them and outlives the document: an issue
// document's events are the issue's (events_one_owner, ownerForArtifact), so that row carries no
// artifact id. A document made again under the same title takes the removed one's ref_key, the id
// of the same node, and so names no run as having changed it but its own.
//
// The document's node is stated gone before its row goes, in the store's order (node, row, event,
// facts), and the state tuple is appended in the batch that appends the artifact.removed event
// (appendCausingEvent). A document created where the store holds no node at its address yet first
// gets the node its create would have written - live, made by its creator at its created_at, at
// the sentinel, as the backfill writes it - and only then is it stated gone, by the person who
// removed it, at the time this transaction reads from the database's clock under the owner lock it
// holds, before its first write (graphstore.StatementTime), and past that first node's. Where the
// store holds a node already, live or gone, no first node is written.
//
// Each lens invoked on the document records the row it stood on, so the delete of that row leaves
// it stale (refs.StaleSQL); in the transaction that deletes the row the removal states each stale
// lens on the document's node gone through graphstore.WriteState, which takes what stands beneath
// each with it, with one state tuple signed by the person at the removal's time. No lens stands on
// a block of the document, since a document the removal takes holds no block.
//
// The room is closed on every process that holds one, through the room-sync notification this
// transaction sends before it commits (docs.AnnounceDocumentRemoved): a room left open on another
// process is a room over a row that has gone, whose next append meets a foreign key that no longer
// resolves. The removing process closes its own room after the commit (docs.Service.Evict). A
// settlement of the document already under way at the commit reads the row gone and ends without a
// word.
func (s *server) removeArtifact(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	pool, err := s.readyPool()
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	var waits context.Context
	for {
		busy := s.removeArtifactOnce(w, r, actor)
		if busy == nil {
			return
		}
		s.log().Info(rowsHeldRewrite, "writer", "artifact-removal", "owner", r.PathValue("id"), "error", busy)
		if waits == nil {
			var cancel context.CancelFunc
			waits, cancel = context.WithTimeout(r.Context(), artifactRemovalLockWait)
			defer cancel()
		}
		refused, err := pool.WaitForRefusedTry(waits, busy)
		switch {
		case !refused, err != nil && r.Context().Err() == nil:
			s.writeHandlerError(w, r, busy)
			return
		case err != nil:
			s.writeHandlerError(w, r, err)
			return
		}
	}
}

// removeArtifactOnce is one attempt of removeArtifact: it answers the request itself, unless one of
// its tries was refused a row another transaction holds, which it rolls back and hands back as
// busy, answering nothing, for removeArtifact to wait out.
func (s *server) removeArtifactOnce(w http.ResponseWriter, r *http.Request, actor model.Actor) (busy error) {
	ctx := r.Context()
	tx, artifact, open, ok := s.beginRemovalWrite(w, r)
	if !ok {
		return nil
	}
	defer tx.Rollback(ctx)
	failed := func(err error) error {
		if errors.Is(err, store.ErrRowsBusy) {
			return err
		}
		s.writeHandlerError(w, r, err)
		return nil
	}
	if artifact.DeletedAt != nil {
		w.WriteHeader(http.StatusNoContent)
		return nil
	}
	if err := refuseClosed(open, refusedWhenClosed); err != nil {
		return failed(err)
	}
	// The refusals the artifact row alone answers, judged before the room's lock: the removal of
	// the spec, of a role document or of anything that is no document waits for no lock a room's
	// own writers hold.
	if refusal := artifactRowIsUntouched(artifact); refusal != nil {
		return failed(refusal)
	}
	// The document's room, after the owner's lock and before anything of the document is read: an
	// append that commits between the read of its stored updates and their delete would be deleted
	// with the document, and one still in flight at the artifact's own delete would meet the
	// foreign key of doc_updates rather than this handler's refusal. The hold took it before the
	// transaction began (removalRoomHold), so this returns at once.
	if err := docs.LockDocumentRoom(ctx, tx, artifact.ID); err != nil {
		return failed(err)
	}
	if refusal := artifactIsUntouched(ctx, tx, artifact); refusal != nil {
		return failed(refusal)
	}
	// What the document's node write reads - whether the store holds the node, each
	// changed_by_run it states now, the time its gone statement takes, and whether a lens stands on
	// it - is read here, under the locks and before the first write, so no read of it runs while the
	// transaction holds an id.
	fits := graphstore.AddressFits(artifact.RefKey)
	var held, lensed bool
	var removedAt time.Time
	var marks []graphstore.Tuple
	if fits {
		var err error
		if _, held, err = graphstore.ReadNode[graphstore.NoAttributes](ctx, tx, graphstore.KindArtifact, artifact.RefKey); err != nil {
			return failed(err)
		}
		if removedAt, err = graphstore.StatementTime(ctx, tx, graphstore.KindArtifact, artifact.RefKey); err != nil {
			return failed(err)
		}
		if !held && !removedAt.After(artifact.CreatedAt) {
			removedAt = artifact.CreatedAt.Add(time.Microsecond)
		}
		if held {
			if marks, err = graphstore.CurrentOut(ctx, tx, graphstore.KindArtifact, artifact.RefKey, []string{graphstore.TupleChangedByRun}); err != nil {
				return failed(err)
			}
		}
		placed, err := graphstore.CurrentIn(ctx, tx, graphstore.KindArtifact, artifact.RefKey, []string{graphstore.TuplePartOf})
		if err != nil {
			return failed(err)
		}
		lensed = slices.ContainsFunc(placed, func(tuple graphstore.Tuple) bool { return tuple.FromKind == graphstore.KindLens })
	}
	if err := store.RunWrite(ctx, tx, func(batch *store.WriteBatch) error {
		for _, clear := range artifactRemovalClears(artifact) {
			batch.QueueTry("clear the "+clear.what+" of the removed document", clear.statement, clear.args...)
		}
		refs.ForgetDocument(batch, artifact.ID)
		return nil
	}); err != nil {
		return failed(err)
	}
	// The document's node, stated gone before its row goes; its state tuple waits for the event.
	var goneNode graphstore.Uncaused
	if fits {
		if !held {
			made := graphstore.ArtifactNode(artifact.RefKey, artifact.Project, deref(artifact.SessionID), artifact.CreatedBy, artifact.CreatedAt)
			if err := graphstore.Write(ctx, tx, []graphstore.Node{made}, nil); err != nil {
				return failed(fmt.Errorf("write the node of the removed document %s: %w", artifact.ID, err))
			}
		}
		gone := graphstore.ArtifactNode(artifact.RefKey, artifact.Project, deref(artifact.SessionID), actor, removedAt)
		gone.State = graphstore.StateGone
		// Each changed_by_run the node states now is retracted with it, by the person who removed
		// it at the same time: a create that brings the node back live would otherwise be named
		// changed by the run that made this document.
		retractions := make([]graphstore.Tuple, len(marks))
		for index, mark := range marks {
			retractions[index] = graphstore.Tuple{
				FromKind: mark.FromKind, FromID: mark.FromID, Kind: mark.Kind, ToKind: mark.ToKind, ToID: mark.ToID,
				At: removedAt, Who: actor, Asserted: false,
			}
		}
		goneNode = graphstore.PlanUncaused([]graphstore.Node{gone}, retractions)
		if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
			graphstore.QueueNodes(b, goneNode)
			return nil
		}); err != nil {
			return failed(fmt.Errorf("state the node of the removed document %s gone: %w", artifact.ID, err))
		}
	}
	if _, err := store.TryWrite(ctx, tx, removeArtifactRow, artifact.ID); err != nil {
		return failed(fmt.Errorf("remove the document %s: %w", artifact.ID, err))
	}
	// Every lens on the document is stale from the delete on, since the row it recorded no longer
	// stands at the address; each goes gone with all that stands under it, by the person who removed
	// the document at the same time, in this transaction.
	if lensed {
		lenses, err := refs.StaleLensesOn(ctx, tx, artifact.RefKey)
		if err == nil {
			_, err = graphstore.WriteState(ctx, tx, lenses, graphstore.StateGone, removedAt.UTC(), actor)
		}
		if err != nil {
			return failed(fmt.Errorf("state the lenses on the removed document %s gone: %w", artifact.ID, err))
		}
	}
	// Every process closes its room of the document, from this transaction's commit. Sent here,
	// after the row is gone and before the commit: a removal that fails to commit announces nothing.
	if err := docs.AnnounceDocumentRemoved(ctx, tx, artifact.ID); err != nil {
		return failed(err)
	}
	event, err := s.appendCausingEvent(ctx, tx, ownerForArtifact(artifact).event(
		"artifact.removed", actor, map[string]any{"artifact": artifact},
	), goneNode)
	if err != nil {
		return failed(err)
	}
	if err := tx.Commit(ctx); err != nil {
		return failed(err)
	}
	s.publish(ctx, event)
	// The eviction outlives the request: a caller that hung up still leaves no room open on a row
	// that has gone. A room this server could not close is logged, not answered: the document is
	// removed, which is what the caller asked for and what every later read sees.
	if err := s.deps.Docs.Evict(context.WithoutCancel(ctx), artifact.ID); err != nil {
		slog.Error("dispatch: close the editor room of a removed document", "artifact", artifact.ID, "error", err)
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// removeArtifactRow is the removal's delete of the artifact row, which runs the cascades of the
// keys that cascade and the checks of those that do not. The same statement deletes the rows of
// the four keys to artifacts(id) that carry no `on delete cascade` and that an untouched document
// can hold - its versions with their form rows (versions.DeleteVersionsTerms), stored updates,
// snapshots and checkpoint - since a key's check runs at
// the statement's end and finds them gone, and its history floor, which no key ties to the
// artifact (doc_history_floors). So the statement stands alone: removeArtifact's wait
// for a row it was refused sends it again in a transaction of its own
// (store.Pool.WaitForRefusedTry), where a delete of the artifact row alone would meet those rows'
// keys and fail rather than wait.
const removeArtifactRow = `
	with ` + versions.DeleteVersionsTerms + `,
	updates as (delete from doc_updates where artifact_id = $1),
	snapshots as (delete from doc_snapshots where artifact_id = $1),
	checkpoints as (delete from doc_checkpoints where artifact_id = $1),
	floors as (delete from doc_history_floors where artifact_id = $1)
	delete from artifacts where id = $1`

// artifactRowIsUntouched answers the refusal the artifact's own row reads, or nil when that row is
// a document of an issue: the kind, the role, the issue's spec and the owner. Each reads a column
// of the row beginRemovalWrite re-read under the owner's lock, so the removal answers them
// before it takes the room's lock. A project's document reads a refusal of its own, because a
// project document's events are its own (events.artifact_id under events_one_owner) and its removal
// event would need the row the removal deletes. An artifact of an agent's conversation names
// neither an issue nor a project and is never a document, so the kind test here is the one it reads.
func artifactRowIsUntouched(artifact model.Artifact) error {
	switch {
	case artifact.Kind != "doc":
		return artifactNotUntouched(artifact, fmt.Sprintf("it is a %s and not a document", artifact.Kind))
	case artifact.Role != "":
		return artifactNotUntouched(artifact, fmt.Sprintf("it plays the %s role", artifact.Role))
	case isSpecDocument(artifact):
		return artifactNotUntouched(artifact, "it is the issue's spec")
	case artifact.IssueKey == nil:
		return projectDocumentRemovalRefusal(artifact)
	}
	return nil
}

// artifactIsUntouched answers the refusal what the document holds reads, or nil when it holds
// nothing and nothing names it: the versions, the unsettled edits, what points at the document and
// what links to it. The tests of the row alone ran before this one (artifactRowIsUntouched).
//
// Each test is read inside tx, the removal's own transaction, and under the document's room lock,
// which removeArtifact takes before it calls this. The versions and the unsettled edits
// are what need that lock: a room's own writer takes no owner lock, so the issue's owner lock this
// transaction holds does not order it. The writers of a comment, an ask, a review, an approval
// request and a check result do take the issue's owner lock, so one that arrives meanwhile waits
// behind this transaction, reads the document again and is refused. Each read is a try
// (store.TryRow): a table another transaction holds in access exclusive mode, as a migration does,
// refuses it at once rather than keep the issue's owner lock and the room held behind it, and the
// removal waits for that table outside its transaction (removeArtifact).
func artifactIsUntouched(ctx context.Context, tx pgx.Tx, artifact model.Artifact) error {
	if _, err := tx.Exec(ctx, untouchedReadsBound); err != nil {
		return fmt.Errorf("bound the reads of what %s holds: %w", artifact.ID, err)
	}
	// The versions, read in one row: how many there are, whether the version the document was made
	// at holds text, and whether any later version does. A document made by typing a title holds
	// version 1 and nothing in it; one made with content holds that content at version 1; one
	// someone wrote in holds what settlement versioned above version 1; and a named version of an
	// empty document is a second empty row. A version holds text where its document text has a
	// byte (versions.DocumentSizeOf, null for a file version), so the read reads no version's body.
	var versionCount int
	var madeWithContent, writtenSince bool
	var settledThrough int64
	if err := store.TryRow(ctx, tx, func(row pgx.Row) error {
		return row.Scan(&versionCount, &madeWithContent, &writtenSince, &settledThrough)
	}, `
		select count(*)::int,
		       coalesce(bool_or(v.number = 1 and coalesce(`+versions.DocumentSizeOf("v")+`, 0) > 0), false),
		       coalesce(bool_or(v.number <> 1 and coalesce(`+versions.DocumentSizeOf("v")+`, 0) > 0), false),
		       coalesce((select latest.doc_update_version from artifact_versions latest
		                 where latest.artifact_id = $1 order by latest.number desc limit 1), 0)
		from artifact_versions v where v.artifact_id = $1
	`, artifact.ID); err != nil {
		return fmt.Errorf("read the versions of %s: %w", artifact.ID, err)
	}
	// Only a document that holds exactly one version whose markdown is empty is removed. More than
	// one version is a second row somebody made: a settled write or a named version. No version at
	// all is a row no route of Dispatch makes - every document is made with its first version in the
	// same transaction - and the removal refuses it all the same.
	switch {
	case writtenSince:
		return artifactNotUntouched(artifact, "it holds writing")
	case madeWithContent:
		return artifactNotUntouched(artifact, "its first version is not empty")
	case versionCount > 1:
		return artifactNotUntouched(artifact, "it holds more than one version")
	case versionCount != 1:
		return artifactNotUntouched(artifact, "it holds no version at all")
	}
	// An edit that has not settled, in the durable terms a room is read by: a doc_updates row above
	// the latest version's doc_update_version, the cursor a version's insert stamps
	// (docs.Ledger.QueueVersion). A live room is not read: a removal from the document's own page
	// always has its room open, and a room that is merely open stores no update.
	// doc_settlements_pending and doc_pending_authors are no part of this either, for the same
	// reason: a settlement pass that writes nothing may leave a row in each, and both cascade with
	// the artifact row.
	var unsettled bool
	if err := store.TryRow(ctx, tx, func(row pgx.Row) error { return row.Scan(&unsettled) }, `
		select exists(select 1 from doc_updates where artifact_id = $1 and version > $2
			and version >= coalesce((select f.floor from doc_history_floors f where f.artifact_id = $1), 0))
	`, artifact.ID, settledThrough); err != nil {
		return fmt.Errorf("read the unsettled edits of %s: %w", artifact.ID, err)
	}
	if unsettled {
		return artifactNotUntouched(artifact, "an edit of it has not settled")
	}
	// What points at the document. An ask or a comment of an issue names one of its documents
	// through its anchor or, for an ask written back as a question block, through
	// block_artifact_id: asks_one_owner and comments_one_owner keep artifact_id for a project's
	// documents, which this route does not remove. An approval request names every document it asks
	// about in approval.documents (artifactPointsQuery).
	var points struct {
		comment, ask, approval, review, result, read bool
	}
	if err := store.TryRow(ctx, tx, func(row pgx.Row) error {
		return row.Scan(&points.comment, &points.ask, &points.approval, &points.review, &points.result, &points.read)
	}, artifactPointsQuery, artifact.ID, artifact.ID, *artifact.IssueKey); err != nil {
		return fmt.Errorf("read what points at %s: %w", artifact.ID, err)
	}
	switch {
	case points.comment:
		return artifactNotUntouched(artifact, "a comment points at it")
	case points.ask:
		return artifactNotUntouched(artifact, "an ask points at it")
	case points.approval:
		return artifactNotUntouched(artifact, "an approval request points at it")
	case points.review:
		return artifactNotUntouched(artifact, "a review points at it")
	case points.result:
		return artifactNotUntouched(artifact, "a check result points at it")
	case points.read:
		return artifactNotUntouched(artifact, "a person has read it")
	}
	// What cites the document, read by package refs, which owns the three tables a link is stored
	// in and the shape of each (refs.DocumentIsCited): a mention of the document in anybody's text,
	// or of a block of it, is work the removal would leave pointing at nothing.
	cited, err := refs.DocumentIsCited(ctx, tx, artifact.ID, artifact.RefKey)
	if err != nil {
		return err
	}
	if cited {
		return artifactNotUntouched(artifact, "something in Dispatch links to it")
	}
	if _, err := tx.Exec(ctx, untouchedReadsBoundEnd); err != nil {
		return fmt.Errorf("end the bound of the reads of what %s holds: %w", artifact.ID, err)
	}
	return nil
}

// untouchedReadsBound sets artifactIsUntouched's transaction-local lock_timeout to its tries' 1 ms
// before the first of them, and untouchedReadsBoundEnd gives the transaction its own back. pgx
// prepares a statement it has not prepared on the connection before the batch that sends it runs,
// so before a try's own bound, and that prepare takes the table's lock: a table held in access
// exclusive mode would keep it waiting inside the transaction for as long as the holder lives.
const (
	untouchedReadsBound    = `set local lock_timeout = '1ms'`
	untouchedReadsBoundEnd = `set local lock_timeout to default`
)

// artifactPointsQuery is artifactIsUntouched's read of what points at the document: $1 and $2 its
// id, $3 its issue's key. Every arm is a read through an index, so the read costs a few pages of
// each index whatever the tables hold: a comment's and an ask's own artifact_id
// (comments_artifact_id, asks_artifact_id), an ask's block_artifact_id through asks_anchor_artifact,
// whose coalesce reads it first, each anchor through its table's anchor index, written as that
// index's expression with the text comparison beside it (docs' anchoredOn says why), and the
// approval requests of the document's own issue (asks_issue_key): a request is an ask of the issue
// of the document it was opened on, and names that document and the issue's Verification document
// (openApprovalAsk, requestArtifactApproval). An `or` of a column and an anchor's text, as
// legion-envoy-v36.7.0 reads them, can use no index, so each such arm was a scan of the whole
// table, every comment and every ask of the instance, inside the removal's transaction. This read
// and refs.DocumentIsCited read through their indexes with their values and under the generic
// plan a cached statement settles on alike: on their tests' fixtures they touched 18 and 14 pages,
// 12 ms and 10 ms at 0.687 ms a page read cold, where a scan of the whole of refs at the census's
// 991,424 rows reads about 16,259 pages, 11 s cold.
var artifactPointsQuery = `
	select exists(select 1 from comments c where c.artifact_id = $1)
	       or exists(select 1 from comments c
	                 where c.anchor is not null and c.anchor->>'artifact_id' = $2 and ` + commentsAnchorUUID + ` = $1::uuid),
	       exists(select 1 from asks k where k.artifact_id = $1 and k.kind <> 'approval')
	       or exists(select 1 from asks k
	                 where coalesce(k.block_artifact_id, (k.anchor->>'artifact_id')::uuid) = $1::uuid
	                   and k.block_artifact_id = $1 and k.kind <> 'approval')
	       or exists(select 1 from asks k
	                 where k.anchor is not null and k.anchor->>'artifact_id' = $2 and ` + asksAnchorUUID + ` = $1::uuid
	                   and k.kind <> 'approval'),
	       exists(select 1 from asks k where k.issue_key = $3 and k.kind = 'approval'
	              and (k.artifact_id = $1 or k.block_artifact_id = $1
	                   or jsonb_path_query_array(k.approval, '$."documents"[*]."artifact_id"') @> to_jsonb($2::text))),
	       exists(select 1 from artifact_reviews w where w.artifact_id = $1),
	       exists(select 1 from check_results c where c.check_artifact_id = $1),
	       exists(select 1 from user_document_reads u where u.artifact_id = $1)`

// commentsAnchorUUID and asksAnchorUUID are the expressions of comments_anchor_artifact (0032) and
// asks_anchor_artifact_id (0148), which a read must write byte for byte for its index to serve it.
var (
	commentsAnchorUUID = `(c.anchor->>'artifact_id')::uuid`
	asksAnchorUUID     = store.CanonicalUUID(`k.anchor->>'artifact_id'`)
)

// artifactNotUntouched is the 409 ARTIFACT_NOT_UNTOUCHED refusing the removal of a document that
// holds something or that something names, saying which test it failed. A document is removed
// while it is still what typing a title made, and anything in it or about it is somebody's work,
// which a removal would take with it.
func artifactNotUntouched(artifact model.Artifact, reason string) error {
	return errorf(apicode.ArtifactNotUntouched,
		"artifact %s (%s) is not untouched: %s; a document is removed only while it holds nothing",
		artifact.Slug, artifact.Name, reason)
}

// projectDocumentRemovalRefusal is the 400 ARTIFACT_PROJECT_DOCUMENT refusing the removal of a
// project's document. A project document's events are its own (events.artifact_id under
// events_one_owner), so its removal event would need the row the removal deletes.
func projectDocumentRemovalRefusal(artifact model.Artifact) error {
	return errorf(apicode.ArtifactProjectDocument,
		"artifact %s (%s) belongs to project %s; a project's document is not removed",
		artifact.Slug, artifact.Name, artifact.Project)
}

// restoreNotAvailable is the 409 RESTORE_NOT_AVAILABLE refusing the restore of a document on a
// server that does not serve restores (restoreArtifact).
func restoreNotAvailable(artifact model.Artifact) error {
	return errorf(apicode.RestoreNotAvailable,
		"artifact %s (%s) is not restored: this Dispatch does not restore documents yet", artifact.Slug, artifact.Name)
}

// artifactClear is one statement the removal runs before it deletes the artifact row, with the
// rows it clears named for the error a failure reports.
type artifactClear struct {
	what      string
	statement string
	args      []any
}

// artifactRemovalClears is every row the artifact's own delete leaves behind that this route can
// meet: the artifact-keyed rows no foreign key reaches at all, since a `references` on them would
// lock the large table it points at for the migration, which those tables say in their own
// migrations (20261101182447_document_search.up.sql, 20261028195714_doc_compaction_owed.up.sql).
// The rows of the keys to artifacts(id) that carry no cascade, which would refuse that delete, go in
// the artifact row's own statement (removeArtifactRow); the keys that do cascade are left to that
// delete, artifact_deletions among them; and the reference rows, which carry no key either, to
// package refs (refs.ForgetDocument).
// document_search_backfill's one row is not cleared, though it carries an artifact_id: that id is
// the search fill's keyset cursor, a position in the fill and not a row of the document, and the
// boot's fill reads that row every time, so deleting it when the cursor named the removed document
// would leave no Dispatch process able to start. document_search_cutover's fill and rebuild cursors
// are positions too, and are kept for the same reason.
//
// The document's search chunks, its complete state, its build and its owed version (migration
// 20261221070000) are cleared with its document_search row: a state or a chunk left would read the
// removed document's words, and an owed row would build a document no version names any more. A
// delete touches no GIN entry, so clearing the chunks of the largest document reads its heap and
// TOAST pages alone.
//
// Five other keys to artifacts(id) carry no cascade - asks.artifact_id, asks.block_artifact_id,
// comments.artifact_id, events.artifact_id and artifact_reviews.artifact_id - and no statement of
// the removal clears them, because no row of them can be there. The untouched test refuses the
// removal while any of them names the document (artifactIsUntouched), and every writer of those
// tables takes the issue's owner lock first, so one that arrives meanwhile waits behind this
// transaction, reads the document again and is refused. A delete written for them would take a
// person's comment, ask or review the day a gap in that test let one through, where the foreign key
// refuses the removal instead.
//
// Four tables name an artifact that legion-envoy-v36.7.0's removal never met. artifact_deletions
// (migration 20261210055750) holds a key to artifacts(id) that cascades, and so do
// doc_guarded_ranges and doc_refused_clients (migration 20261209061329), so the artifact row's own
// delete takes their rows, though no route of this build writes an artifact_deletions row.
// comment_list_marks (migration 20261213074229) holds artifact_id with no key, and its guard
// refuses every delete of its rows; its artifact_id names a project document whose comment list it
// marks (comments_one_owner), and the removal never takes a project document
// (projectDocumentRemovalRefusal) or a document a comment points at (artifactIsUntouched), so no
// row of it can name the document, as for comment_watermarks beside it.
//
// The embedding rows of the document are keyed by its id as text, under no key either: its
// windows (kind document_block, id `<artifact id>#<suffix>`, refs.WriteDocumentWindows), its
// whole-text row of a release before windows (kind document, id the artifact id), and the state
// its windows were stamped at (embedding_window_states). An untouched document has no block, so
// it has no window and no whole-text row (migration 20261102233626 stopped writing those); its
// window arm may still have stamped a state row. The removal clears every embedding row a document
// can have all the same: each would outlive the document, and the store's triggers copy a
// window's vector into meaning_vectors, where a window's delete is what takes that copy (the
// statement trigger meaning_vectors_delete). The window delete reads embeddings_window_owner, the
// index on (kind, split_part(id, '#', 1)) the indexer's own per-owner delete reads.
func artifactRemovalClears(artifact model.Artifact) []artifactClear {
	id := []any{artifact.ID}
	return []artifactClear{
		{what: "search rows", statement: `delete from document_search where artifact_id = $1`, args: id},
		{what: "search owed", statement: `delete from document_search_owed where artifact_id = $1`, args: id},
		{what: "search build", statement: `delete from document_search_builds where artifact_id = $1`, args: id},
		{what: "search state", statement: `delete from document_search_state where artifact_id = $1`, args: id},
		{what: "search chunks", statement: `delete from document_search_chunks where artifact_id = $1`, args: id},
		{what: "compaction owed", statement: `delete from doc_compaction_owed where artifact_id = $1`, args: id},
		{what: "search terms owed", statement: `delete from search_term_queue where artifact_id = $1`, args: id},
		{what: "inbox threads", statement: `delete from user_threads where artifact_id = $1`, args: id},
		{what: "embedding windows", statement: `delete from embeddings where kind = 'document_block' and split_part(id, '#', 1) = $1::text`, args: id},
		{what: "whole-text embedding", statement: `delete from embeddings where kind = 'document' and id = $1::text`, args: id},
		{what: "window state", statement: `delete from embedding_window_states where kind = 'document_block' and owner_key = $1::text`, args: id},
	}
}
