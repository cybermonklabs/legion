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
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

func (s *server) restoreArtifact(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.CorrectionActor(w, r, core.V2Body[core.ActorInput](r).Actor); !ok {
		return
	}
	artifact, err := core.LoadArtifactRowByID(r.Context(), s.Deps.Store.Pool, r.PathValue("id"))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.WriteHandlerError(w, r, restoreRefusal(artifact))
}

func restoreRefusal(artifact model.Artifact) error {
	if refusal := deletedNotDocumentRefusal(artifact); refusal != nil {
		return refusal
	}
	return restoreNotAvailable(artifact)
}

func (s *server) beginRemovalWrite(w http.ResponseWriter, r *http.Request) (pgx.Tx, model.Artifact, bool, bool) {
	tx, artifact, _, open, ok := s.openArtifactWrite(w, r, true)
	return tx, artifact, open, ok
}

func deletedNotDocumentRefusal(artifact model.Artifact) error {
	switch {
	case artifact.IssueKey == nil && artifact.Project == "":
		return core.Errorf(apicode.ArtifactKindMismatch,
			"artifact %s (%s) is a file of an agent's conversation; only a document of an issue or a project is restored",
			artifact.Slug, artifact.Name)
	case artifact.Kind != "doc":
		return core.Errorf(apicode.ArtifactKindMismatch,
			"artifact %s (%s) is a %s; only a document of an issue or a project is restored",
			artifact.Slug, artifact.Name, artifact.Kind)
	}
	return nil
}

// 404 ARTIFACT_NOT_FOUND before any lock is taken (withinSeenDocument, through beginRemovalWrite's
// its order: a closed issue's document, 409 ISSUE_CLOSED (refuseClosed); what the row alone answers
func (s *server) removeArtifact(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	bounded, cancel := core.BoundedTransaction(r.Context())
	defer cancel()
	r = r.WithContext(bounded)
	ctx := r.Context()
	tx, artifact, open, ok := s.beginRemovalWrite(w, r)
	if !ok {
		return
	}
	defer tx.Rollback(ctx)
	if artifact.DeletedAt != nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if err := core.RefuseClosed(open, core.RefusedWhenClosed); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if refusal := artifactRowIsUntouched(artifact); refusal != nil {
		s.WriteHandlerError(w, r, refusal)
		return
	}
	if err := docs.LockDocumentRoom(ctx, tx, artifact.ID); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if refusal := artifactIsUntouched(ctx, tx, artifact); refusal != nil {
		s.WriteHandlerError(w, r, refusal)
		return
	}
	fits := graphstore.AddressFits(artifact.RefKey)
	var held, lensed bool
	var removedAt time.Time
	var marks []graphstore.Tuple
	if fits {
		var err error
		if _, held, err = graphstore.ReadNode[graphstore.NoAttributes](ctx, tx, graphstore.KindArtifact, artifact.RefKey); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if removedAt, err = graphstore.StatementTime(ctx, tx, graphstore.KindArtifact, artifact.RefKey); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if !held && !removedAt.After(artifact.CreatedAt) {
			removedAt = artifact.CreatedAt.Add(time.Microsecond)
		}
		if held {
			if err := store.AsOwnerIn(ctx, tx, store.OwnerStatesDerivedGraph, func(q store.Queryer) error {
				marks, err = graphstore.CurrentOut(ctx, q, graphstore.KindArtifact, artifact.RefKey, []string{graphstore.TupleChangedByRun})
				return err
			}); err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
		}
		placed, err := graphstore.CurrentIn(ctx, tx, graphstore.KindArtifact, artifact.RefKey, []string{graphstore.TuplePartOf})
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		lensed = slices.ContainsFunc(placed, func(tuple graphstore.Tuple) bool { return tuple.FromKind == graphstore.KindLens })
	}
	var goneNode graphstore.Uncaused
	if fits {
		if !held {
			made := graphstore.ArtifactNode(artifact.RefKey, artifact.Project, core.Deref(artifact.SessionID), artifact.CreatedBy, artifact.CreatedAt)
			if err := graphstore.Write(ctx, tx, []graphstore.Node{made}, nil); err != nil {
				s.WriteHandlerError(w, r, fmt.Errorf("write the node of the removed document %s: %w", artifact.ID, err))
				return
			}
		}
		gone := graphstore.ArtifactNode(artifact.RefKey, artifact.Project, core.Deref(artifact.SessionID), actor, removedAt)
		gone.State = graphstore.StateGone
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
			s.WriteHandlerError(w, r, fmt.Errorf("state the node of the removed document %s gone: %w", artifact.ID, err))
			return
		}
	}
	if _, err := tx.Exec(ctx, `select from artifacts where id = $1 for update`, artifact.ID); err != nil {
		s.WriteHandlerError(w, r, fmt.Errorf("lock the removed document %s: %w", artifact.ID, err))
		return
	}
	if err := store.AsOwner(ctx, tx, store.OwnerMaintainsDocumentWork, func(tx pgx.Tx) error {
		return clearRemoved(ctx, tx, artifactWorkClears(artifact))
	}); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := clearRemoved(ctx, tx, artifactRemovalClears(artifact)); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := refs.ForgetDocument(ctx, tx, artifact.ID); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	sent, err := docs.AnnounceDocumentRemoved(ctx, tx, artifact.ID)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if _, err := tx.Exec(ctx, `delete from artifacts where id = $1`, artifact.ID); err != nil {
		s.WriteHandlerError(w, r, fmt.Errorf("remove the document %s: %w", artifact.ID, err))
		return
	}
	if lensed {
		lenses, err := refs.StaleLensesOn(ctx, tx, artifact.RefKey)
		if err == nil {
			_, err = graphstore.WriteState(ctx, tx, lenses, graphstore.StateGone, removedAt.UTC(), actor)
		}
		if err != nil {
			s.WriteHandlerError(w, r, fmt.Errorf("state the lenses on the removed document %s gone: %w", artifact.ID, err))
			return
		}
	}
	event, err := s.AppendCausingEvent(ctx, tx, core.OwnerForArtifact(artifact).Event(
		"artifact.removed", actor, map[string]any{"artifact": artifact},
	), goneNode)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := commitUnderBound(ctx, tx); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.Publish(ctx, event)
	s.Deps.Docs.CountRoomSyncSends(sent)
	if err := s.Deps.Docs.Evict(context.WithoutCancel(ctx), artifact.ID); err != nil {
		slog.Error("dispatch: close the editor room of a removed document", "artifact", artifact.ID, "error", err)
	}
	w.WriteHeader(http.StatusNoContent)
}

func artifactRowIsUntouched(artifact model.Artifact) error {
	switch {
	case artifact.Kind != "doc":
		return artifactNotUntouched(artifact, fmt.Sprintf("it is a %s and not a document", artifact.Kind))
	case artifact.Role != "":
		return artifactNotUntouched(artifact, fmt.Sprintf("it plays the %s role", artifact.Role))
	case core.IsSpecDocument(artifact):
		return artifactNotUntouched(artifact, "it is the issue's spec")
	case artifact.IssueKey == nil:
		return projectDocumentRemovalRefusal(artifact)
	}
	return nil
}

func artifactIsUntouched(ctx context.Context, q core.Queryer, artifact model.Artifact) error {
	var versionCount int
	var madeWithContent, writtenSince bool
	var settledThrough int64
	if err := q.QueryRow(ctx, `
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
	if err := q.QueryRow(ctx, `
		select exists(select 1 from doc_updates where artifact_id = $1 and version > $2)
	`, artifact.ID, settledThrough).Scan(&unsettled); err != nil {
		return fmt.Errorf("read the unsettled edits of %s: %w", artifact.ID, err)
	}
	if unsettled {
		return artifactNotUntouched(artifact, "an edit of it has not settled")
	}
	var points documentPoints
	if err := store.AsOwnerIn(ctx, q, store.OwnerChecksDocumentRemoval, func(q store.Queryer) error {
		var err error
		points, err = pointsAtDocument(ctx, q, artifact.ID)
		return err
	}); err != nil {
		return err
	}
	if points != (documentPoints{}) {
		if core.ViewerHidesRows(ctx) {
			var err error
			if points, err = pointsAtDocument(ctx, q, artifact.ID); err != nil {
				return err
			}
		}
		return artifactNotUntouched(artifact, points.reason())
	}
	cited, err := refs.DocumentIsCited(ctx, q, artifact.ID, artifact.RefKey)
	if err != nil {
		return err
	}
	if cited {
		return artifactNotUntouched(artifact, documentLinked)
	}
	return nil
}

const documentLinked = "something in Dispatch links to it"

type documentPoints struct {
	comment, ask, approval, review, result, read bool
}

func (points documentPoints) reason() string {
	switch {
	case points.comment:
		return "a comment points at it"
	case points.ask:
		return "an ask points at it"
	case points.approval:
		return "an approval request points at it"
	case points.review:
		return "a review points at it"
	case points.result:
		return "a check result points at it"
	case points.read:
		return "a person has read it"
	}
	return documentLinked
}

func pointsAtDocument(ctx context.Context, q store.Queryer, id string) (documentPoints, error) {
	var points documentPoints
	if err := q.QueryRow(ctx, `
		select exists(select 1 from comments c
		              where c.artifact_id = $1 or c.anchor->>'artifact_id' = $2),
		       exists(select 1 from `+askrows.Judged(askrows.Kind, askrows.ArtifactID, askrows.BlockArtifactID, askrows.Anchor)+` k where k.kind <> 'approval'
		              and (k.artifact_id = $1 or k.block_artifact_id = $1 or k.anchor->>'artifact_id' = $2)),
		       exists(select 1 from `+askrows.Judged(askrows.Kind, askrows.ArtifactID, askrows.BlockArtifactID, askrows.Approval)+` k where k.kind = 'approval'
		              and (k.artifact_id = $1 or k.block_artifact_id = $1
		                   or jsonb_path_query_array(k.approval, '$."documents"[*]."artifact_id"') @> to_jsonb($2::text))),
		       exists(select 1 from artifact_reviews w where w.artifact_id = $1),
		       exists(select 1 from check_results c where c.check_artifact_id = $1),
		       exists(select 1 from user_document_reads u where u.artifact_id = $1)
	`, id, id).Scan(&points.comment, &points.ask, &points.approval, &points.review, &points.result, &points.read); err != nil {
		return documentPoints{}, fmt.Errorf("read what points at %s: %w", id, err)
	}
	return points, nil
}

func artifactNotUntouched(artifact model.Artifact, reason string) error {
	return core.Errorf(apicode.ArtifactNotUntouched,
		"artifact %s (%s) is not untouched: %s; a document is removed only while it holds nothing",
		artifact.Slug, artifact.Name, reason)
}

func projectDocumentRemovalRefusal(artifact model.Artifact) error {
	return core.Errorf(apicode.ArtifactProjectDocument,
		"artifact %s (%s) belongs to project %s; a project's document is not removed",
		artifact.Slug, artifact.Name, artifact.Project)
}

func restoreNotAvailable(artifact model.Artifact) error {
	return core.Errorf(apicode.RestoreNotAvailable,
		"artifact %s (%s) is not restored: this Dispatch does not restore documents yet", artifact.Slug, artifact.Name)
}

type artifactClear struct {
	what      string
	statement string
	args      []any
}

func clearRemoved(ctx context.Context, tx pgx.Tx, clears []artifactClear) error {
	for _, clear := range clears {
		if _, err := tx.Exec(ctx, clear.statement, clear.args...); err != nil {
			return fmt.Errorf("clear the %s of the removed document: %w", clear.what, err)
		}
	}
	return nil
}

func artifactWorkClears(artifact model.Artifact) []artifactClear {
	id := []any{artifact.ID}
	return []artifactClear{
		{what: "versions", statement: versions.DeleteVersionsOf, args: id},
		{what: "compaction owed", statement: `delete from doc_compaction_owed where artifact_id = $1`, args: id},
	}
}

func artifactRemovalClears(artifact model.Artifact) []artifactClear {
	id := []any{artifact.ID}
	return []artifactClear{
		{what: "stored updates", statement: `delete from doc_updates where artifact_id = $1`, args: id},
		{what: "snapshots", statement: `delete from doc_snapshots where artifact_id = $1`, args: id},
		{what: "checkpoints", statement: `delete from doc_checkpoints where artifact_id = $1`, args: id},
		{what: "search rows", statement: `delete from document_search where artifact_id = $1`, args: id},
		{what: "inbox threads", statement: `delete from user_threads where artifact_id = $1`, args: id},
		{what: "whole-text embedding", statement: `delete from embeddings where kind = 'document' and id = $1::text`, args: id},
		{what: "embedding windows", statement: `with locked as materialized (
			select e.kind, e.id from embeddings e
			where e.kind = 'document_block'
				and e.id = any(array(select held.id from public.dispatch_embedding_window_keys('document_block', array[$1::text]) held))
			order by e.kind, e.id for update of e
		) delete from embeddings e using locked where e.kind = locked.kind and e.id = locked.id`, args: id},
		{what: "window state", statement: `delete from embedding_window_states where kind = 'document_block' and owner_key = $1::text`, args: id},
	}
}
