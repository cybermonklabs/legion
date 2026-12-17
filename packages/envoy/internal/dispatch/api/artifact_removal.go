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
)

// artifactRemovalLockTimeout bounds each lock wait of a removal once it holds the issue's owner
// lock: the document's room, the tables and rows its reads and deletes take, and the check of each
// foreign key to artifacts (id) that the delete of the artifact row runs. Every comment, ask and
// upload of the issue queues behind that owner lock, so a removal that meets a lock it cannot take
// gives up rather than hold them for as long as the lock's holder lives: Postgres ends the waiting
// statement with lock_not_available (55P03), the transaction rolls back with nothing removed, and
// the route answers 500 INTERNAL, as it answers any statement that failed (writeHandlerError). The
// document stands as it was, and the removal sent again once the holder lets go removes it.
//
// It is set after the owner lock, which it leaves unbounded: every writer of the issue waits its
// turn for that lock, and its holder writes and commits. It is five seconds, the bound the
// migration runner gives every migration (pgmigrate.LockTimeout), and not the 200 ms of a search's
// progress read (embeddingProjectKeysFilledLockWait), whose answer that search can do without. The
// removal waits on purpose for a room's own writer - a batch of browser updates, a compaction, a
// snapshot - to let the room's lock go, so that it reads what that writer stored and refuses
// (artifactIsUntouched), and 200 ms would refuse a removal behind any such writer that ran longer.
const artifactRemovalLockTimeout = `set local lock_timeout = '5s'`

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
// 404 ARTIFACT_NOT_FOUND before any lock is taken (withinSeenDocument, through
// openArtifactWriteAttempt's read by id). A document a database already holds marked deleted,
// which no route of this build writes and a database a build that wrote the mark served can hold,
// is answered 204 with nothing written: its mark and its count stand. Then the refusals the
// release before the mark answered, in its order: a closed issue's document, 409 ISSUE_CLOSED
// (refuseClosed); what the row alone answers (artifactRowIsUntouched); and what the document holds
// (artifactIsUntouched).
//
// It takes two locks: the owner's lock (openArtifactWriteAttempt), as the title correction does
// (renameArtifact), so a correction and a removal of one owner cannot each miss the other, and then
// the document's room (docs.LockDocumentRoom), which is the lock a durable write of the document
// takes. In that order, which is the one docs/persistence.go states: the owner's lock first, then
// the room, as a settlement takes them, and a room's own writers take no owner lock, so this joins
// no lock cycle. After both it writes the document's node, whose every writer takes the owner's
// lock first.
//
// Every lock it waits for after the owner's lock waits at most artifactRemovalLockTimeout: the
// room's, and each lock its reads and its deletes take, among them the checks of the foreign keys
// to artifacts (id) that the delete of the artifact row runs, each such check a probe of an index
// led by its key's column. A wait past it ends the statement, the transaction rolls back with
// nothing removed, and the route answers as it answers any statement that failed.
//
// What the document holds needs the room's lock and is read under it (artifactIsUntouched),
// inside this transaction and from the row this transaction re-read: a version written, an edit
// typed, or a comment, ask, review, approval request, check result, read mark or link left
// between the request and the lock refuses the removal rather than being deleted with the
// document. An append of another process either committed before the room's lock was taken,
// which refuses the removal, or waits for this transaction and then meets the row that has gone.
//
// The rows go in one transaction: first the rows the artifact's own delete would leave behind or
// be refused by (artifactRemovalClears) and the reference rows package refs keeps for the
// document (refs.ForgetDocument); then the document's node, stated gone with each changed_by_run
// it states now retracted; then the artifact row, which cascades the keys that do cascade, its row
// of artifact_deletions among them; then every lens on the document that the delete left stale,
// with all that stands under each. The artifact.removed event is appended after them and outlives
// the document: an issue document's events are the issue's (events_one_owner, ownerForArtifact),
// so that row carries no artifact id. A document made again under the same title takes the removed
// one's ref_key, the id of the same node, and so names no run as having changed it but its own.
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
// word. A changed lens subtree rolls back the whole attempt and replans on the server, up to
// statePlanAttempts total attempts, before answering 409 STATE_CONTENDED.
func (s *server) removeArtifact(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	for range statePlanAttempts {
		removed, event, err := s.removeArtifactAttempt(r.Context(), r.PathValue("id"), actor)
		if errors.Is(err, graphstore.ErrStatePlanChanged) {
			continue
		}
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if removed != "" {
			s.publish(r.Context(), event)
			// The eviction outlives the request: a caller that hung up still leaves no room open on
			// a row that has gone. A room this server could not close is logged, not answered: the
			// document is removed, which is what the caller asked for and what every later read sees.
			if err := s.deps.Docs.Evict(context.WithoutCancel(r.Context()), removed); err != nil {
				slog.Error("dispatch: close the editor room of a removed document", "artifact", removed, "error", err)
			}
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	s.writeHandlerError(w, r, errStateContended)
}

// removeArtifactAttempt owns one removal transaction. It answers the removed document's id and its
// event only after committing, leaving the answer, the publication and the eviction to its caller,
// and no id for a document a database already holds marked deleted, which it leaves as it is.
func (s *server) removeArtifactAttempt(ctx context.Context, id string, actor model.Actor) (string, model.Event, error) {
	tx, artifact, _, open, err := s.openArtifactWriteAttempt(ctx, id, true)
	if err != nil {
		return "", model.Event{}, err
	}
	defer tx.Rollback(ctx)
	if artifact.DeletedAt != nil {
		return "", model.Event{}, nil
	}
	if err := refuseClosed(open, refusedWhenClosed); err != nil {
		return "", model.Event{}, err
	}
	// The refusals the artifact row alone answers, judged before the room's lock: the removal of
	// the spec, of a role document or of anything that is no document waits for no lock a room's
	// own writers hold.
	if refusal := artifactRowIsUntouched(artifact); refusal != nil {
		return "", model.Event{}, refusal
	}
	// From here on each lock the removal waits for, the room's first, waits at most
	// artifactRemovalLockTimeout; the owner's lock above was waited for as every writer of the
	// issue waits for it.
	if _, err := tx.Exec(ctx, artifactRemovalLockTimeout); err != nil {
		return "", model.Event{}, fmt.Errorf("bound the lock waits of the removal of %s: %w", artifact.ID, err)
	}
	// The document's room, taken after the owner's lock and before anything of the document is
	// read: an append that commits between the read of its stored updates and their delete
	// would be deleted with the document, and one still in flight at the artifact's own delete
	// would meet the foreign key of doc_updates rather than this handler's refusal.
	if err := docs.LockDocumentRoom(ctx, tx, artifact.ID); err != nil {
		return "", model.Event{}, err
	}
	// The refusals that need the lock: the versions, the edits that have not settled, what
	// points at the document and what links to it.
	if refusal := artifactIsUntouched(ctx, tx, artifact); refusal != nil {
		return "", model.Event{}, refusal
	}
	// What the document's node write reads - whether the store holds the node, each
	// changed_by_run it states now, the time its gone statement takes, and whether a lens stands on
	// it - is read here, under the locks and before the first write, so no read of it runs while the
	// transaction holds an id.
	fits := graphstore.AddressFits(artifact.RefKey)
	var held, lensed bool
	var cascade []graphstore.Node
	var removedAt time.Time
	var marks []graphstore.Tuple
	if fits {
		var err error
		if _, held, err = graphstore.ReadNode[graphstore.NoAttributes](ctx, tx, graphstore.KindArtifact, artifact.RefKey); err != nil {
			return "", model.Event{}, err
		}
		if removedAt, err = graphstore.StatementTime(ctx, tx, graphstore.KindArtifact, artifact.RefKey); err != nil {
			return "", model.Event{}, err
		}
		if !held && !removedAt.After(artifact.CreatedAt) {
			removedAt = artifact.CreatedAt.Add(time.Microsecond)
		}
		if held {
			if marks, err = graphstore.CurrentOut(ctx, tx, graphstore.KindArtifact, artifact.RefKey, []string{graphstore.TupleChangedByRun}); err != nil {
				return "", model.Event{}, err
			}
		}
		placed, err := graphstore.CurrentIn(ctx, tx, graphstore.KindArtifact, artifact.RefKey, []string{graphstore.TuplePartOf})
		if err != nil {
			return "", model.Event{}, err
		}
		lensed = slices.ContainsFunc(placed, func(tuple graphstore.Tuple) bool { return tuple.FromKind == graphstore.KindLens })
		if lensed {
			cascade, err = documentLensCascade(ctx, tx, placed)
			if err != nil {
				return "", model.Event{}, err
			}
		}
	}
	for _, clear := range artifactRemovalClears(artifact) {
		if _, err := tx.Exec(ctx, clear.statement, clear.args...); err != nil {
			return "", model.Event{}, fmt.Errorf("clear the %s of the removed document: %w", clear.what, err)
		}
	}
	// What package refs holds for the document: its own mentions, the index it is owed and the
	// backoff its own mentions were deferred under, through that package's own statements.
	if err := refs.ForgetDocument(ctx, tx, artifact.ID); err != nil {
		return "", model.Event{}, err
	}
	// The document's node, stated gone before its row goes; its state tuple waits for the event.
	var goneNode graphstore.Uncaused
	if fits {
		if err := store.EnableGraphTransaction(tx, graphstore.WriterOf(actor)); err != nil {
			return "", model.Event{}, err
		}
		if !held {
			made := graphstore.ArtifactNode(artifact.RefKey, artifact.Project, deref(artifact.SessionID), artifact.CreatedBy, artifact.CreatedAt)
			if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
				graphstore.RegisterWrite(b, graphstore.Uncaused{Nodes: cascade})
				graphstore.QueueWrite(b, []graphstore.Node{made}, nil)
				return nil
			}); err != nil {
				return "", model.Event{}, fmt.Errorf("write the node of the removed document %s: %w", artifact.ID, err)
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
			graphstore.RegisterWrite(b, graphstore.Uncaused{Nodes: cascade})
			graphstore.QueueNodes(b, goneNode)
			return nil
		}); err != nil {
			return "", model.Event{}, fmt.Errorf("state the node of the removed document %s gone: %w", artifact.ID, err)
		}
		// The first graph batch held the complete pre-delete plan. Compare the
		// placement and subtree again under those heads before removing the row;
		// neither a lost node nor a new node may turn this cascade into a subset.
		if err := checkDocumentLensPlan(ctx, tx, artifact.RefKey, cascade); err != nil {
			return "", model.Event{}, err
		}
	}
	if _, err := tx.Exec(ctx, `delete from artifacts where id = $1`, artifact.ID); err != nil {
		return "", model.Event{}, fmt.Errorf("remove the document %s: %w", artifact.ID, err)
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
			return "", model.Event{}, fmt.Errorf("state the lenses on the removed document %s gone: %w", artifact.ID, err)
		}
	}
	// Every process closes its room of the document, from this transaction's commit. Sent here,
	// after the row is gone and before the commit, for the reason the seam gives: a removal that
	// fails to commit announces nothing.
	if err := docs.AnnounceDocumentRemoved(ctx, tx, artifact.ID); err != nil {
		return "", model.Event{}, err
	}
	// The event and the gone statement it causes, in one batch (appendCausingEvent).
	event, err := s.appendCausingEvent(ctx, tx, ownerForArtifact(artifact).event(
		"artifact.removed", actor, map[string]any{"artifact": artifact},
	), goneNode)
	if err != nil {
		return "", model.Event{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return "", model.Event{}, err
	}
	return artifact.ID, event, nil
}

// checkDocumentLensPlan rereads the document's lens cascade under its held heads
// and refuses a changed set before the document's row is deleted.
func checkDocumentLensPlan(ctx context.Context, q store.Queryer, refKey string, planned []graphstore.Node) error {
	placed, err := graphstore.CurrentIn(ctx, q, graphstore.KindArtifact, refKey, []string{graphstore.TuplePartOf})
	if err != nil {
		return err
	}
	current, err := documentLensCascade(ctx, q, placed)
	if err != nil {
		return err
	}
	return graphstore.CheckStatePlan(planned, current)
}

// documentLensCascade reads every non-gone lens placed on the document and its
// complete subtree, including nodes hidden from the caller.
func documentLensCascade(ctx context.Context, q store.Queryer, placed []graphstore.Tuple) ([]graphstore.Node, error) {
	var lenses []graphstore.Node
	for index := range placed {
		placement := &placed[index]
		if placement.FromKind != graphstore.KindLens {
			continue
		}
		node, found, err := graphstore.ReadNode[graphstore.LensAttributes](ctx, q, placement.FromKind, placement.FromID)
		if err != nil {
			return nil, err
		}
		if found && node.State != graphstore.StateGone {
			lenses = append(lenses, node)
		}
	}
	return graphstore.StateNodes(ctx, q, lenses, graphstore.StateGone)
}

// artifactRowIsUntouched answers the refusal the artifact's own row reads, or nil when that row is
// a document of an issue: the kind, the role, the issue's spec and the owner. Each reads a column
// of the row openArtifactWriteAttempt re-read under the owner's lock, so the removal answers them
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
// behind this transaction, reads the document again and is refused.
func artifactIsUntouched(ctx context.Context, tx pgx.Tx, artifact model.Artifact) error {
	// The versions, read in one row: how many there are, whether the version the document was made
	// at holds text, and whether any later version does. A document made by typing a title holds
	// version 1 and nothing in it; one made with content holds that content at version 1; one
	// someone wrote in holds what settlement versioned above version 1; and a named version of an
	// empty document is a second empty row.
	var versions int
	var madeWithContent, writtenSince bool
	var settledThrough int64
	if err := tx.QueryRow(ctx, `
		select count(*)::int,
		       coalesce(bool_or(v.number = 1 and coalesce(octet_length(v.markdown), 0) > 0), false),
		       coalesce(bool_or(v.number <> 1 and coalesce(octet_length(v.markdown), 0) > 0), false),
		       coalesce((select latest.doc_update_version from artifact_versions latest
		                 where latest.artifact_id = $1 order by latest.number desc limit 1), 0)
		from artifact_versions v where v.artifact_id = $1
	`, artifact.ID).Scan(&versions, &madeWithContent, &writtenSince, &settledThrough); err != nil {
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
	case versions > 1:
		return artifactNotUntouched(artifact, "it holds more than one version")
	case versions != 1:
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
	if err := tx.QueryRow(ctx, `
		select exists(select 1 from doc_updates where artifact_id = $1 and version > $2)
	`, artifact.ID, settledThrough).Scan(&unsettled); err != nil {
		return fmt.Errorf("read the unsettled edits of %s: %w", artifact.ID, err)
	}
	if unsettled {
		return artifactNotUntouched(artifact, "an edit of it has not settled")
	}
	// What points at the document. An ask or a comment of an issue names one of its documents
	// through its anchor or, for an ask written back as a question block, through
	// block_artifact_id: asks_one_owner and comments_one_owner keep artifact_id for a project's
	// documents, which this route does not remove. An approval request names every document it asks
	// about in approval.documents.
	var points struct {
		comment, ask, approval, review, result, read bool
	}
	if err := tx.QueryRow(ctx, `
		select exists(select 1 from comments c
		              where c.artifact_id = $1 or c.anchor->>'artifact_id' = $2),
		       exists(select 1 from asks k where k.kind <> 'approval'
		              and (k.artifact_id = $1 or k.block_artifact_id = $1 or k.anchor->>'artifact_id' = $2)),
		       exists(select 1 from asks k where k.kind = 'approval'
		              and (k.artifact_id = $1 or k.block_artifact_id = $1
		                   or jsonb_path_query_array(k.approval, '$."documents"[*]."artifact_id"') @> to_jsonb($2::text))),
		       exists(select 1 from artifact_reviews w where w.artifact_id = $1),
		       exists(select 1 from check_results c where c.check_artifact_id = $1),
		       exists(select 1 from user_document_reads u where u.artifact_id = $1)
	`, artifact.ID, artifact.ID).Scan(
		&points.comment, &points.ask, &points.approval, &points.review, &points.result, &points.read,
	); err != nil {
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
	return nil
}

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
// meet, in key order.
//
// The first four are the foreign keys to artifacts(id) that carry no `on delete cascade` and that
// an untouched document can hold, so the delete of the artifact row would be refused while any of
// them stood. The rest are the artifact-keyed rows no foreign key reaches at all: a `references` on
// them would lock the large table it points at for the migration, which those tables say in their
// own migrations (20261101182447_document_search.up.sql, 20261028195714_doc_compaction_owed.up.sql).
// The keys that do cascade are left to the artifact row's own delete, artifact_deletions among them,
// and the reference rows, which carry no key either, to package refs (refs.ForgetDocument).
// document_search_backfill's one row is not cleared, though it carries an artifact_id: that id is
// the search fill's keyset cursor, a position in the fill and not a row of the document, and the
// boot's fill reads that row every time, so deleting it when the cursor named the removed document
// would leave no Dispatch process able to start.
//
// Five more keys to artifacts(id) carry no cascade - asks.artifact_id, asks.block_artifact_id,
// comments.artifact_id, events.artifact_id and artifact_reviews.artifact_id - and no statement here
// clears them, because no row of them can be there. The untouched test refuses the removal while
// any of them names the document (artifactIsUntouched), and every writer of those tables takes the
// issue's owner lock first, so one that arrives meanwhile waits behind this transaction, reads the
// document again and is refused. A delete written for them would take a person's comment, ask or
// review the day a gap in that test let one through, where the foreign key refuses the removal
// instead.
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
		{what: "versions", statement: `delete from artifact_versions where artifact_id = $1`, args: id},
		{what: "stored updates", statement: `delete from doc_updates where artifact_id = $1`, args: id},
		{what: "snapshots", statement: `delete from doc_snapshots where artifact_id = $1`, args: id},
		{what: "checkpoints", statement: `delete from doc_checkpoints where artifact_id = $1`, args: id},
		{what: "search rows", statement: `delete from document_search where artifact_id = $1`, args: id},
		{what: "compaction owed", statement: `delete from doc_compaction_owed where artifact_id = $1`, args: id},
		{what: "search terms owed", statement: `delete from search_term_queue where artifact_id = $1`, args: id},
		{what: "inbox threads", statement: `delete from user_threads where artifact_id = $1`, args: id},
		{what: "embedding windows", statement: `delete from embeddings where kind = 'document_block' and split_part(id, '#', 1) = $1::text`, args: id},
		{what: "whole-text embedding", statement: `delete from embeddings where kind = 'document' and id = $1::text`, args: id},
		{what: "window state", statement: `delete from embedding_window_states where kind = 'document_block' and owner_key = $1::text`, args: id},
	}
}
