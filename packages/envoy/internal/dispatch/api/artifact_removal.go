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
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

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

func artifactDeletedError(artifact model.Artifact) error {
	if artifact.DeletedAt == nil || artifact.DeletedBy == nil {
		return nil
	}
	return &artifactDeletedRefusal{artifact: artifact}
}

func liveArtifact(artifact model.Artifact, err error) (model.Artifact, error) {
	if err == nil {
		err = artifactDeletedError(artifact)
	}
	if err != nil {
		return model.Artifact{}, err
	}
	return artifact, nil
}

type artifactDeletedRefusal struct {
	artifact model.Artifact
}

type artifactDeletedBody struct {
	Code      string      `json:"code"`
	DeletedAt time.Time   `json:"deleted_at"`
	DeletedBy model.Actor `json:"deleted_by"`
	Error     string      `json:"error"`
}

func (refusal *artifactDeletedRefusal) Error() string {
	by := refusal.artifact.DeletedBy
	return fmt.Sprintf("artifact %s (%s) was deleted by %s %s at %s; this Dispatch does not restore documents yet",
		refusal.artifact.Slug, refusal.artifact.Name, by.Kind, by.ID,
		refusal.artifact.DeletedAt.UTC().Format(time.RFC3339))
}

func (refusal *artifactDeletedRefusal) body(code string) artifactDeletedBody {
	return artifactDeletedBody{
		Code: code, DeletedAt: *refusal.artifact.DeletedAt, DeletedBy: refusal.artifact.DeletedBy.Recorded(),
		Error: refusal.Error(),
	}
}

func (s *server) removeArtifact(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	bounded, cancel := boundedTransaction(r.Context())
	defer cancel()
	r = r.WithContext(bounded)
	type removal struct {
		artifact string
		event    model.Event
	}
	done, err := replanned(func() (removal, error) {
		removed, event, err := s.removeArtifactAttempt(r.Context(), r.PathValue("id"), actor)
		return removal{artifact: removed, event: event}, err
	})
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if done.artifact != "" {
		s.publish(r.Context(), done.event)
		// The eviction outlives the request: a caller that hung up still leaves no room open on
		// a row that has gone. A room this server could not close is logged, not answered: the
		// document is removed, which is what the caller asked for and what every later read sees.
		if err := s.deps.Docs.Evict(context.WithoutCancel(r.Context()), done.artifact); err != nil {
			slog.Error("dispatch: close the editor room of a removed document", "artifact", done.artifact, "error", err)
		}
	}
	w.WriteHeader(http.StatusNoContent)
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
	if refusal := artifactRowIsUntouched(artifact); refusal != nil {
		return "", model.Event{}, refusal
	}
	if err := docs.LockDocumentRoom(ctx, tx, artifact.ID); err != nil {
		return "", model.Event{}, err
	}
	// The refusals that need the lock: the versions, the edits that have not settled, what
	// points at the document and what links to it.
	if refusal := artifactIsUntouched(ctx, tx, artifact); refusal != nil {
		return "", model.Event{}, refusal
	}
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
			cascade, err = graphstore.LensCascade(ctx, tx, graphstore.KindArtifact, artifact.RefKey)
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
		retractions := make([]graphstore.Tuple, len(marks))
		for index, mark := range marks {
			retractions[index] = graphstore.Tuple{
				FromKind: mark.FromKind, FromID: mark.FromID, Kind: mark.Kind, ToKind: mark.ToKind, ToID: mark.ToID,
				At: removedAt, Who: actor, Asserted: false,
			}
		}
		goneNode = graphstore.PlanUncaused([]graphstore.Node{gone}, retractions)
		// The batch that states the node gone holds the heads of the complete pre-delete plan, and
		// reads the lens cascade again under them, before its writes, so the read adds no statement
		// while the transaction holds an id. Neither a lost node nor a new node may turn this cascade
		// into a subset: a changed set rolls the attempt back before the row is removed.
		var current func() []graphstore.Node
		if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
			graphstore.RegisterWrite(b, graphstore.Uncaused{Nodes: cascade})
			current = graphstore.QueueLensCascade(b, graphstore.KindArtifact, artifact.RefKey)
			graphstore.QueueNodes(b, goneNode)
			return nil
		}); err != nil {
			return "", model.Event{}, fmt.Errorf("state the node of the removed document %s gone: %w", artifact.ID, err)
		}
		if err := graphstore.CheckStatePlan(cascade, current()); err != nil {
			return "", model.Event{}, err
		}
	}
	if _, err := tx.Exec(ctx, `delete from artifacts where id = $1`, artifact.ID); err != nil {
		return "", model.Event{}, fmt.Errorf("remove the document %s: %w", artifact.ID, err)
	}
	if lensed {
		lenses, err := refs.StaleLensesOn(ctx, tx, artifact.RefKey)
		if err == nil {
			_, err = graphstore.WriteState(ctx, tx, lenses, graphstore.StateGone, removedAt.UTC(), actor)
		}
		if err != nil {
			return "", model.Event{}, fmt.Errorf("state the lenses on the removed document %s gone: %w", artifact.ID, err)
		}
	}
	if err := docs.AnnounceDocumentRemoved(ctx, tx, artifact.ID); err != nil {
		return "", model.Event{}, err
	}
	// The event and the gone statement it causes, in one batch, the transaction's last: it carries
	// the graph transaction's commit tail, so the commit sends COMMIT alone (store.RunLastWrite).
	event, err := s.appendCausingEvent(ctx, tx, ownerForArtifact(artifact).event(
		"artifact.removed", actor, map[string]any{"artifact": artifact},
	), goneNode, store.RunLastWrite)
	if err != nil {
		return "", model.Event{}, err
	}
	if err := commitUnderBound(ctx, tx); err != nil {
		return "", model.Event{}, err
	}
	return artifact.ID, event, nil
}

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

func artifactIsUntouched(ctx context.Context, tx pgx.Tx, artifact model.Artifact) error {
	var versionCount int
	var madeWithContent, writtenSince bool
	var settledThrough int64
	if err := tx.QueryRow(ctx, `
		select count(*)::int,
		       coalesce(bool_or(v.number = 1 and coalesce(`+versions.DocumentSizeOf("v")+`, 0) > 0), false),
		       coalesce(bool_or(v.number <> 1 and coalesce(`+versions.DocumentSizeOf("v")+`, 0) > 0), false),
		       coalesce((select latest.doc_update_version from artifact_versions latest
		                 where latest.artifact_id = $1 order by latest.number desc limit 1), 0)
		from artifact_versions v where v.artifact_id = $1
	`, artifact.ID).Scan(&versionCount, &madeWithContent, &writtenSince, &settledThrough); err != nil {
		return fmt.Errorf("read the versions of %s: %w", artifact.ID, err)
	}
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
	var unsettled bool
	if err := tx.QueryRow(ctx, `
		select exists(select 1 from doc_updates where artifact_id = $1 and version > $2)
	`, artifact.ID, settledThrough).Scan(&unsettled); err != nil {
		return fmt.Errorf("read the unsettled edits of %s: %w", artifact.ID, err)
	}
	if unsettled {
		return artifactNotUntouched(artifact, "an edit of it has not settled")
	}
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
	cited, err := refs.DocumentIsCited(ctx, tx, artifact.ID, artifact.RefKey)
	if err != nil {
		return err
	}
	if cited {
		return artifactNotUntouched(artifact, "something in Dispatch links to it")
	}
	return nil
}

func artifactNotUntouched(artifact model.Artifact, reason string) error {
	return errorf(apicode.ArtifactNotUntouched,
		"artifact %s (%s) is not untouched: %s; a document is removed only while it holds nothing",
		artifact.Slug, artifact.Name, reason)
}

func projectDocumentRemovalRefusal(artifact model.Artifact) error {
	return errorf(apicode.ArtifactProjectDocument,
		"artifact %s (%s) belongs to project %s; a project's document is not removed",
		artifact.Slug, artifact.Name, artifact.Project)
}

func restoreNotAvailable(artifact model.Artifact) error {
	return errorf(apicode.RestoreNotAvailable,
		"artifact %s (%s) is not restored: this Dispatch does not restore documents yet", artifact.Slug, artifact.Name)
}

type artifactClear struct {
	what      string
	statement string
	args      []any
}

func artifactRemovalClears(artifact model.Artifact) []artifactClear {
	id := []any{artifact.ID}
	return []artifactClear{
		{what: "versions", statement: versions.DeleteVersionsOf, args: id},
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
