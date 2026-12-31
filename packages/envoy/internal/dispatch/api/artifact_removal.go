package api

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/deleteflag"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text/mentions"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

type documentDeleteRequestFlagKey struct{}

func (s *server) markedDeleteAllowsCaller(r *http.Request, flag deleteflag.Flag, actor model.Actor, human bool) (*http.Request, bool) {
	if flag.Mode() != "project" {
		return r, flag.Mode() == "on"
	}
	r, seen, resolved, err := s.RequestViewerOf(r)
	if err != nil || !resolved {
		return r, false
	}
	canonicalizeUUIDPath(*v2DocumentIDs(), r, r.SetPathValue)
	viewer := refs.Viewer{Human: human, Session: core.RequestSession(r), Origins: s.Deps.Origins, Projects: seen}
	id, allowed, err := s.markedDeleteAdmits(r.Context(), s.Deps.Store.Pool, flag, r.PathValue("id"), actor, viewer)
	if err != nil || !allowed {
		return r, false
	}
	r.SetPathValue("id", id)
	return r, true
}

func (s *server) markedDeleteAdmits(ctx context.Context, q core.Queryer, flag deleteflag.Flag, id string, actor model.Actor, viewer refs.Viewer) (string, bool, error) {
	if flag.Mode() != "project" {
		return id, flag.Mode() == "on", nil
	}
	if access.SeesEveryRow(viewer.Projects) {
		viewer.Projects = *model.ServerViewer
	}
	if mentions.IsIDPrefix(id) {
		whole, err := s.WholeID(ctx, q, "artifact", refs.Scope{}, id, actor.Recorded(), viewer)
		if err != nil || whole == "" {
			return id, false, err
		}
		id = whole
	}
	project, _, err := artifactProject(ctx, q, id)
	if err != nil {
		return id, false, err
	}
	return id, flag.Allows(project) && viewer.Projects.Reads(project), nil
}

func (s *server) deleteArtifact(w http.ResponseWriter, r *http.Request) {
	s.deleteArtifactRequest(w, r, true)
}

func (s *server) deleteArtifactV2(w http.ResponseWriter, r *http.Request) {
	s.deleteArtifactRequest(w, r, false)
}

func (s *server) deleteArtifactRequest(w http.ResponseWriter, r *http.Request, legacyBody bool) {
	flag, _ := r.Context().Value(documentDeleteRequestFlagKey{}).(deleteflag.Flag)
	bounded, cancel := core.BoundedTransaction(r.Context())
	defer cancel()
	r = r.WithContext(bounded)
	artifact, err := s.artifactForMarkWrite(r)
	if !flag.Allows(artifact.Project) {
		actor, ok := s.ActingPerson(w, r)
		if !ok {
			return
		}
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		s.removeArtifact(w, r, artifact, actor)
		return
	}
	var input core.ActorInput
	if legacyBody {
		if !s.DecodeOptionalJSON(w, r, &input) {
			return
		}
	} else {
		input = core.V2Body[core.ActorInput](r)
	}
	actor, ok := s.CorrectionActor(w, r, input.Actor)
	if !ok {
		return
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.deleteArtifactAs(w, r, artifact, actor)
}

func (s *server) artifactForMarkWrite(r *http.Request) (model.Artifact, error) {
	pool, err := s.ReadyPool()
	if err != nil {
		return model.Artifact{}, err
	}
	return core.LoadArtifactRowByID(r.Context(), pool, r.PathValue("id"))
}

func (s *server) beginDocumentMarkWrite(w http.ResponseWriter, r *http.Request, found model.Artifact) (pgx.Tx, model.Artifact, bool, bool) {
	tx, artifact, _, open, ok := s.lockArtifactWrite(w, r, found, true)
	return tx, artifact, open, ok
}

func (s *server) deleteArtifactAs(w http.ResponseWriter, r *http.Request, found model.Artifact, actor model.Actor) {
	ctx := r.Context()
	tx, artifact, _, ok := s.beginDocumentMarkWrite(w, r, found)
	if !ok {
		return
	}
	defer tx.Rollback(ctx)
	if refusal := markedDeleteRefusal(ctx, tx, artifact); refusal != nil {
		s.WriteHandlerError(w, r, refusal)
		return
	}
	if artifact.DeletedAt != nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if err := docs.LockDocumentRoom(ctx, tx, artifact.ID); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	tx = boundedCommitTx{tx}
	documentCtx, ledger := s.Deps.Docs.Join(ctx, tx)
	defer ledger.Discard()
	events, err := s.WithdrawDocumentAsks(documentCtx, tx, ledger, artifact, actor)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	deletedBy, err := core.EncodeJSON(actor)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := core.QueueExec(ledger, deletedMarkStatement, artifact.ID, deletedBy); err != nil {
		s.WriteHandlerError(w, r, fmt.Errorf("mark the document %s deleted: %w", artifact.ID, err))
		return
	}
	if _, err := docs.AnnounceDocumentRemoved(documentCtx, tx, artifact.ID); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	removed, err := s.QueueEvent(ledger, model.ArtifactRemoved.New(
		core.OwnerForArtifact(artifact).Event("", actor, nil), actor, model.ArtifactRemovalEventPayload{Artifact: artifact},
	))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := ledger.Commit(ctx); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.Publish(ctx, core.AppendedEvents(append(events, removed)...)...)
	w.WriteHeader(http.StatusNoContent)
}

const deletedMarkStatement = `
	insert into artifact_deletions as d (artifact_id, deleted_at, deleted_by, delete_count)
	select a.id, now(), $2::jsonb, 1 from artifacts a where a.id = $1
	on conflict (artifact_id) do update
		set deleted_at = excluded.deleted_at, deleted_by = excluded.deleted_by, delete_count = d.delete_count + 1`

func (s *server) restoreArtifact(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.CorrectionActor(w, r, core.V2Body[core.ActorInput](r).Actor)
	if !ok {
		return
	}
	flag := s.DocumentDeleteFlag()
	bounded, cancel := core.BoundedTransaction(r.Context())
	defer cancel()
	r = r.WithContext(bounded)
	found, err := s.artifactForMarkWrite(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if !flag.Allows(found.Project) {
		s.WriteHandlerError(w, r, restoreRefusal(found, false))
		return
	}
	ctx := r.Context()
	tx, artifact, open, ok := s.beginDocumentMarkWrite(w, r, found)
	if !ok {
		return
	}
	defer tx.Rollback(ctx)
	if refusal := restoreRefusal(artifact, true); refusal != nil {
		s.WriteHandlerError(w, r, refusal)
		return
	}
	if artifact.DeletedAt == nil {
		if err := core.LoadArtifactDetails(ctx, tx, []*model.Artifact{&artifact}); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		core.WriteJSON(w, http.StatusOK, artifact)
		return
	}
	tx = boundedCommitTx{tx}
	documentCtx, ledger := s.Deps.Docs.Join(ctx, tx)
	defer ledger.Discard()
	if err := core.QueueExec(ledger, clearedMarkStatement, artifact.ID); err != nil {
		s.WriteHandlerError(w, r, fmt.Errorf("clear the deleted mark of the document %s: %w", artifact.ID, err))
		return
	}
	restored := artifact
	restored.DeletedAt, restored.DeletedBy = nil, nil
	events, err := s.RestoreDocumentAsks(documentCtx, tx, ledger, restored, open, actor)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := docs.LockDocumentRoom(ctx, tx, artifact.ID); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := s.Deps.Docs.SettleRestoredDocument(documentCtx, restored.ID); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	event, err := s.QueueEvent(ledger, model.ArtifactRestored.New(
		core.OwnerForArtifact(restored).Event("", actor, nil), actor, model.ArtifactRemovalEventPayload{Artifact: restored},
	))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := ledger.CommitReading(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return core.LoadArtifactDetails(ctx, tx, []*model.Artifact{&restored})
	}); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.Deps.Docs.Reread()
	s.Publish(ctx, core.AppendedEvents(append(events, event)...)...)
	core.WriteJSON(w, http.StatusOK, restored)
}

const clearedMarkStatement = `
	update artifact_deletions d set deleted_at = null, deleted_by = null where d.artifact_id = $1`

func markedDeleteRefusal(ctx context.Context, q core.Queryer, artifact model.Artifact) error {
	if refusal := deletedNotDocumentRefusal(artifact, "deleted"); refusal != nil {
		return refusal
	}
	return documentDeleteProtection(ctx, q, artifact, apicode.ArtifactNotDeletable)
}

func restoreRefusal(artifact model.Artifact, allowMarkedRestore bool) error {
	if refusal := deletedNotDocumentRefusal(artifact, "restored"); refusal != nil {
		return refusal
	}
	if !allowMarkedRestore {
		return restoreNotAvailable(artifact)
	}
	return nil
}

func deletedNotDocumentRefusal(artifact model.Artifact, write string) error {
	switch {
	case artifact.IssueKey == nil && artifact.Project == "":
		return core.Errorf(apicode.ArtifactKindMismatch,
			"artifact %s (%s) is a file of an agent's conversation; only a document of an issue or a project is %s",
			artifact.Slug, artifact.Name, write)
	case artifact.Kind != "doc":
		return core.Errorf(apicode.ArtifactKindMismatch,
			"artifact %s (%s) is a %s; only a document of an issue or a project is %s",
			artifact.Slug, artifact.Name, artifact.Kind, write)
	}
	return nil
}

func documentDeleteProtection(ctx context.Context, q core.Queryer, artifact model.Artifact, code apicode.Code) error {
	reason := ""
	switch role := core.DocumentRoleOf(artifact); {
	case artifact.Primary:
		reason = "it is the issue's primary document"
	case role != "":
		reason = "it plays the " + role + " role"
	case artifact.IssueKey != nil && (artifact.Role == "decisions" || artifact.Role == "" && artifact.Slug == refs.RetiredDecisionsSlug):
		var owed bool
		const owedToDecisionsStep = `select exists (select 1 from decisions_documents() where id = $1)`
		if err := q.QueryRow(ctx, owedToDecisionsStep, artifact.ID).Scan(&owed); err != nil {
			return fmt.Errorf("read whether the decisions step owes %s: %w", artifact.ID, err)
		}
		if !owed {
			return nil
		}
		reason = "the decisions step has not yet moved it into the spec"
	default:
		return nil
	}
	return core.Errorf(code, "artifact %s (%s) is not deletable: %s", artifact.Slug, artifact.Name, reason)
}

func lockRemovedDocument(ctx context.Context, tx pgx.Tx, artifactID string) error {
	return store.ExecLockWait(ctx, tx, `select from artifacts where id = $1 for update`, artifactID)
}

func (s *server) removeArtifact(w http.ResponseWriter, r *http.Request, found model.Artifact, actor model.Actor) {
	ctx := r.Context()
	tx, artifact, open, ok := s.beginDocumentMarkWrite(w, r, found)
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
			if marks, err = graphstore.CurrentOut(ctx, tx, graphstore.KindArtifact, artifact.RefKey, []string{graphstore.TupleChangedByRun}); err != nil {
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
	if err := lockRemovedDocument(ctx, tx, artifact.ID); err != nil {
		s.WriteHandlerError(w, r, fmt.Errorf("lock the removed document %s: %w", artifact.ID, err))
		return
	}
	for _, clear := range artifactRemovalClears(artifact) {
		if _, err := tx.Exec(ctx, clear.statement, clear.args...); err != nil {
			s.WriteHandlerError(w, r, fmt.Errorf("clear the %s of the removed document: %w", clear.what, err))
			return
		}
	}
	if err := refs.ForgetDocument(ctx, tx, artifact.ID); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	signals, err := docs.AnnounceDocumentRemoved(ctx, tx, artifact.ID)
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
	event, err := s.AppendCausingEvent(ctx, tx, model.ArtifactRemoved.New(
		core.OwnerForArtifact(artifact).Event("", actor, nil), actor, model.ArtifactRemovalEventPayload{Artifact: artifact},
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
	s.Deps.Docs.PublishRoomSignals(signals)
	if err := s.Deps.Docs.Evict(context.WithoutCancel(ctx), artifact.ID); err != nil {
		slog.Error("dispatch: close the editor room of a removed document", append([]any{"artifact", artifact.ID}, apirefusal.LogFields(err)...)...)
	}
	w.WriteHeader(http.StatusNoContent)
}

func artifactRowIsUntouched(artifact model.Artifact) error {
	switch {
	case artifact.Kind != "doc":
		return artifactNotUntouched(artifact, fmt.Sprintf("it is not a document (kind %s)", artifact.Kind))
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
	refuse := func(reason string) error {
		if protection := documentDeleteProtection(ctx, q, artifact, apicode.ArtifactNotUntouched); protection != nil {
			return protection
		}
		return artifactNotUntouched(artifact, reason+"; "+core.DocumentDeleteOffReason(artifact.Project))
	}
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
		return refuse("it holds writing")
	case madeWithContent:
		return refuse("its first version is not empty")
	case versionCount > 1:
		return refuse("it holds more than one version")
	case versionCount != 1:
		return refuse("it holds no version at all")
	}
	var unsettled bool
	if err := q.QueryRow(ctx, `
		select exists(select 1 from doc_updates where artifact_id = $1 and version > $2)
	`, artifact.ID, settledThrough).Scan(&unsettled); err != nil {
		return fmt.Errorf("read the unsettled edits of %s: %w", artifact.ID, err)
	}
	if unsettled {
		return refuse("an edit of it has not settled")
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
		return refuse("a comment points at it")
	case points.ask:
		return refuse("an ask points at it")
	case points.approval:
		return refuse("an approval request points at it")
	case points.review:
		return refuse("a review points at it")
	case points.result:
		return refuse("a check result points at it")
	case points.read:
		return refuse("a person has read it")
	}
	cited, err := refs.DocumentIsCited(ctx, q, artifact.ID, artifact.RefKey)
	if err != nil {
		return err
	}
	if cited {
		return refuse("something in Dispatch links to it")
	}
	return nil
}

func artifactNotUntouched(artifact model.Artifact, reason string) error {
	return core.Errorf(apicode.ArtifactNotUntouched,
		"artifact %s (%s) is not untouched: %s",
		artifact.Slug, artifact.Name, reason)
}

func projectDocumentRemovalRefusal(artifact model.Artifact) error {
	return core.Errorf(apicode.ArtifactProjectDocument,
		"artifact %s (%s) is not removed: %s",
		artifact.Slug, artifact.Name, core.DocumentDeleteOffReason(artifact.Project))
}

func restoreNotAvailable(artifact model.Artifact) error {
	return core.Errorf(apicode.RestoreNotAvailable,
		"artifact %s (%s) is not restored: %s", artifact.Slug, artifact.Name, core.DocumentDeleteOffReason(artifact.Project))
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
		{what: "inbox threads", statement: `delete from user_threads where artifact_id = $1`, args: id},
		{what: "embedding windows", statement: `delete from embeddings where kind = 'document_block' and split_part(id, '#', 1) = $1::text`, args: id},
		{what: "whole-text embedding", statement: `delete from embeddings where kind = 'document' and id = $1::text`, args: id},
		{what: "window state", statement: `delete from embedding_window_states where kind = 'document_block' and owner_key = $1::text`, args: id},
	}
}
