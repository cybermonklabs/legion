package documents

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
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/wirekit"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/marks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

func (s *Server) restoreArtifact(w http.ResponseWriter, r *http.Request) {
	if _, ok := conversationkit.Of(s.Server).CorrectionActor(w, r, core.V2Body[core.ActorInput](r).Actor); !ok {
		return
	}
	artifact, err := core.LoadArtifactRowByID(r.Context(), s.Deps.Store.Pool, r.PathValue("id"))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.WriteHandlerError(w, r, RestoreRefusal(artifact))
}

func RestoreRefusal(artifact model.Artifact) error {
	if refusal := deletedNotDocumentRefusal(artifact); refusal != nil {
		return refusal
	}
	return restoreNotAvailable(artifact)
}

func (s *Server) beginRemovalWrite(ctx context.Context, id string) (pgx.Tx, model.Artifact, bool, error) {
	tx, artifact, _, open, err := s.openArtifactWrite(ctx, id, true)
	return tx, artifact, open, err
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

func lockRemovedDocument(ctx context.Context, tx pgx.Tx, artifactID string) error {
	return store.ExecLockWait(ctx, tx, `select from artifacts where id = $1 for update`, artifactID)
}

func (s *Server) deleteArtifact(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	if err := s.removeDocument(r.Context(), r.PathValue("id"), actor); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) removeDocument(ctx context.Context, id string, actor model.Actor) error {
	marked, bound := core.WithTransactionBound(ctx)
	tx, artifact, open, err := s.beginRemovalWrite(marked, id)
	if err != nil {
		return core.AtTransactionBound(marked, err)
	}
	ctx, cancel := bound.Within(marked)
	defer cancel()
	defer tx.Rollback(ctx)
	return core.AtTransactionBound(ctx, s.removeArtifact(ctx, tx, artifact, open, actor))
}

func (s *Server) removeArtifact(ctx context.Context, tx pgx.Tx, artifact model.Artifact, open bool, actor model.Actor) error {
	if artifact.DeletedAt != nil {
		return nil
	}
	if err := core.RefuseClosed(open, core.RefusedWhenClosed); err != nil {
		return err
	}
	if refusal := ArtifactRowIsUntouched(artifact); refusal != nil {
		return refusal
	}
	written, err := s.writeRemoval(ctx, tx, artifact, actor)
	if err != nil {
		if wirekit.StoppedBeforeCommit(ctx, err) {
			_ = store.AbortTransaction(ctx, tx)
		}
		return err
	}
	defer store.HoldTurn(tx)()
	if err := commitUnderBound(ctx, tx); err != nil {
		return err
	}
	s.Publish(ctx, written.event)
	s.Deps.Docs.PublishRoomSignals(written.signals)
	if err := s.Deps.Docs.Evict(context.WithoutCancel(ctx), artifact.ID); err != nil {
		slog.Error("dispatch: close the editor room of a removed document", append([]any{"artifact", artifact.ID}, apirefusal.LogFields(err)...)...)
	}
	return nil
}

type removal struct {
	event   model.Event
	signals docs.RoomSignals
}

func (s *Server) writeRemoval(ctx context.Context, tx pgx.Tx, artifact model.Artifact, actor model.Actor) (removal, error) {
	if err := docs.LockDocumentRoom(ctx, tx, artifact.ID); err != nil {
		return removal{}, err
	}
	if refusal := ArtifactIsUntouched(ctx, tx, artifact); refusal != nil {
		return removal{}, refusal
	}
	fits := graphstore.AddressFits(artifact.RefKey)
	var held, lensed bool
	var removedAt time.Time
	var marks []graphstore.Tuple
	if fits {
		var err error
		if _, held, err = graphstore.ReadNode[graphstore.NoAttributes](ctx, tx, graphstore.KindArtifact, artifact.RefKey); err != nil {
			return removal{}, err
		}
		if removedAt, err = graphstore.StatementTime(ctx, tx, graphstore.KindArtifact, artifact.RefKey); err != nil {
			return removal{}, err
		}
		if !held && !removedAt.After(artifact.CreatedAt) {
			removedAt = artifact.CreatedAt.Add(time.Microsecond)
		}
		if held {
			if marks, err = graphstore.CurrentOut(ctx, tx, graphstore.KindArtifact, artifact.RefKey, []string{graphstore.TupleChangedByRun}); err != nil {
				return removal{}, err
			}
		}
		placed, err := graphstore.CurrentIn(ctx, tx, graphstore.KindArtifact, artifact.RefKey, []string{graphstore.TuplePartOf})
		if err != nil {
			return removal{}, err
		}
		lensed = slices.ContainsFunc(placed, func(tuple graphstore.Tuple) bool { return tuple.FromKind == graphstore.KindLens })
	}
	var goneNode graphstore.Uncaused
	if fits {
		if !held {
			made := graphstore.ArtifactNode(artifact.RefKey, artifact.Project, core.Deref(artifact.SessionID), artifact.CreatedBy, artifact.CreatedAt)
			if err := graphstore.Write(ctx, tx, []graphstore.Node{made}, nil); err != nil {
				return removal{}, fmt.Errorf("write the node of the removed document %s: %w", artifact.ID, err)
			}
		}
		gone := graphstore.ArtifactNode(artifact.RefKey, artifact.Project, core.Deref(artifact.SessionID), actor, removedAt)
		gone.State = graphstore.StateGone
		retractions := make([]graphstore.Tuple, len(marks))
		for index, mark := range marks {
			retractions[index] = graphstore.Tuple{
				FromKind: mark.FromKind, FromID: mark.FromID, Kind: graphstore.LinkChangedByRun, ToKind: mark.ToKind, ToID: mark.ToID,
				At: removedAt, Who: actor, Asserted: false,
			}
		}
		goneNode = graphstore.PlanUncaused([]graphstore.Node{gone}, retractions)
		if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
			graphstore.QueueNodes(b, goneNode)
			return nil
		}); err != nil {
			return removal{}, fmt.Errorf("state the node of the removed document %s gone: %w", artifact.ID, err)
		}
	}
	if err := lockRemovedDocument(ctx, tx, artifact.ID); err != nil {
		return removal{}, fmt.Errorf("lock the removed document %s: %w", artifact.ID, err)
	}
	for _, clear := range artifactRemovalClears(artifact) {
		if _, err := tx.Exec(ctx, clear.statement, clear.args...); err != nil {
			return removal{}, fmt.Errorf("clear the %s of the removed document: %w", clear.what, err)
		}
	}
	if err := refs.ForgetDocument(ctx, tx, artifact.ID); err != nil {
		return removal{}, err
	}
	signals, err := docs.AnnounceDocumentRemoved(ctx, tx, artifact.ID)
	if err != nil {
		return removal{}, err
	}
	if _, err := tx.Exec(ctx, `delete from artifacts where id = $1`, artifact.ID); err != nil {
		return removal{}, fmt.Errorf("remove the document %s: %w", artifact.ID, err)
	}
	if lensed {
		lenses, err := refs.StaleLensesOn(ctx, tx, artifact.RefKey)
		if err == nil {
			_, err = graphstore.WriteState(ctx, tx, lenses, graphstore.StateGone, removedAt.UTC(), actor)
		}
		if err != nil {
			return removal{}, fmt.Errorf("state the lenses on the removed document %s gone: %w", artifact.ID, err)
		}
	}
	event, err := s.AppendCausingEvent(ctx, tx, model.ArtifactRemoved.New(
		core.OwnerForArtifact(artifact).Event(actor), actor, model.ArtifactRemovalEventPayload{Artifact: artifact},
	), goneNode)
	return removal{event: event, signals: signals}, err
}

func ArtifactRowIsUntouched(artifact model.Artifact) error {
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

func ArtifactIsUntouched(ctx context.Context, q core.Queryer, artifact model.Artifact) error {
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
	var points struct {
		comment, ask, approval, review, result, read bool
	}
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
	cited, err := refs.DocumentIsCited(ctx, q, artifact.ID, artifact.RefKey)
	if err != nil {
		return err
	}
	if cited {
		return artifactNotUntouched(artifact, "something in Dispatch links to it")
	}
	return nil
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

func artifactRemovalClears(artifact model.Artifact) []artifactClear {
	id := []any{artifact.ID}
	return []artifactClear{
		{what: "versions", statement: versions.DeleteVersionsOf, args: id},
		{what: "stored updates", statement: docs.DeleteUpdatesStatement, args: id},
		{what: "snapshots", statement: docs.DeleteSnapshotsStatement, args: id},
		{what: "checkpoints", statement: docs.DeleteCheckpointStatement, args: id},
		{what: "search rows", statement: `delete from document_search where artifact_id = $1`, args: id},
		{what: "compaction owed", statement: docs.DeleteCompactionOwedStatement, args: id},
		{what: "inbox threads", statement: marks.DeleteThreadsOf, args: id},
		{what: "embedding windows", statement: `delete from embeddings where kind = 'document_block' and split_part(id, '#', 1) = $1::text`, args: id},
		{what: "whole-text embedding", statement: `delete from embeddings where kind = 'document' and id = $1::text`, args: id},
	}
}
