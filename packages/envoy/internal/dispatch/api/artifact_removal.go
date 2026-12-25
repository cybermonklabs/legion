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

func (s *server) documentDeleteFlag() deleteflag.Flag {
	return deleteflag.Read(s.deps.DocumentDeleteFile)
}

func (s *server) markedDeleteAllowsCaller(r *http.Request, flag deleteflag.Flag, actor model.Actor, human bool) (*http.Request, bool) {
	switch flag.String() {
	case "on":
		return r, true
	case "off", "invalid":
		return r, false
	}
	r = r.WithContext(context.WithValue(r.Context(), resolvedCallerKey{}, resolvedCaller{actor: actor, human: human}))
	r, seen, resolved, err := s.requestViewerOf(r)
	if err != nil || !resolved {
		return r, false
	}
	if viewerSeesEveryRow(seen) {
		seen = *model.ServerViewer
	}
	canonicalizeUUIDPath(r, "id")
	id := r.PathValue("id")
	if mentions.IsIDPrefix(id) {
		viewer := refs.Viewer{Human: human, Session: requestSession(r), Origins: s.deps.Origins, Projects: seen}
		id, err = s.wholeID(r.Context(), "artifact", refs.Scope{}, id, actor.Recorded(), viewer)
		if err != nil || id == "" {
			return r, false
		}
	}
	project, _, err := artifactProject(r.Context(), s.deps.Store.Pool, id)
	if err != nil || !flag.Allows(project) || !viewerReads(seen, project) {
		return r, false
	}
	r.SetPathValue("id", id)
	return r, true
}

func (s *server) deleteArtifact(w http.ResponseWriter, r *http.Request) {
	s.deleteArtifactRequest(w, r, true)
}

func (s *server) deleteArtifactV2(w http.ResponseWriter, r *http.Request) {
	s.deleteArtifactRequest(w, r, false)
}

func (s *server) deleteArtifactRequest(w http.ResponseWriter, r *http.Request, legacyBody bool) {
	flag, _ := r.Context().Value(documentDeleteRequestFlagKey{}).(deleteflag.Flag)
	bounded, cancel := boundedTransaction(r.Context())
	defer cancel()
	r = r.WithContext(bounded)
	artifact, err := s.artifactForMarkWrite(r)
	if !flag.Allows(artifact.Project) {
		actor, ok := s.actingPerson(w, r)
		if !ok {
			return
		}
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		s.removeArtifact(w, r, artifact, actor)
		return
	}
	var input actorInput
	if legacyBody {
		if !s.decodeOptionalJSON(w, r, &input) {
			return
		}
	} else {
		input = v2Body[actorInput](r)
	}
	actor, ok := s.correctionActor(w, r, input.Actor)
	if !ok {
		return
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.deleteArtifactAs(w, r, artifact, actor)
}

func (s *server) artifactForMarkWrite(r *http.Request) (model.Artifact, error) {
	pool, err := s.readyPool()
	if err != nil {
		return model.Artifact{}, err
	}
	return loadArtifactRowByID(r.Context(), pool, r.PathValue("id"))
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
	if refusal := deletedNotDocumentRefusal(artifact, "deleted"); refusal != nil {
		s.writeHandlerError(w, r, refusal)
		return
	}
	if refusal := documentNotDeletableRefusal(artifact); refusal != nil {
		s.writeHandlerError(w, r, refusal)
		return
	}
	if refusal := decisionsDocumentDeleteRefusal(ctx, tx, artifact, apicode.ArtifactNotDeletable); refusal != nil {
		s.writeHandlerError(w, r, refusal)
		return
	}
	if artifact.DeletedAt != nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if err := docs.LockDocumentRoom(ctx, tx, artifact.ID); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	tx = boundedCommitTx{tx}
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
	w.WriteHeader(http.StatusNoContent)
}

const deletedMarkStatement = `
	insert into artifact_deletions as d (artifact_id, deleted_at, deleted_by, delete_count)
	select a.id, now(), $2::jsonb, 1 from artifacts a where a.id = $1
	on conflict (artifact_id) do update
		set deleted_at = excluded.deleted_at, deleted_by = excluded.deleted_by, delete_count = d.delete_count + 1`

func (s *server) restoreArtifact(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.correctionActor(w, r, v2Body[actorInput](r).Actor)
	if !ok {
		return
	}
	flag := s.documentDeleteFlag()
	bounded, cancel := boundedTransaction(r.Context())
	defer cancel()
	r = r.WithContext(bounded)
	found, err := s.artifactForMarkWrite(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if !flag.Allows(found.Project) {
		if refusal := deletedNotDocumentRefusal(found, "restored"); refusal != nil {
			s.writeHandlerError(w, r, refusal)
		} else {
			s.writeHandlerError(w, r, restoreNotAvailable(found))
		}
		return
	}
	ctx := r.Context()
	tx, artifact, open, ok := s.beginDocumentMarkWrite(w, r, found)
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
	tx = boundedCommitTx{tx}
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

const clearedMarkStatement = `
	update artifact_deletions d set deleted_at = null, deleted_by = null where d.artifact_id = $1`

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

func decisionsDocumentDeleteRefusal(ctx context.Context, tx pgx.Tx, artifact model.Artifact, code apicode.Code) error {
	if artifact.IssueKey == nil || (artifact.Role != "decisions" && (artifact.Role != "" || artifact.Slug != refs.RetiredDecisionsSlug)) {
		return nil
	}
	var owed bool
	const owedToDecisionsStep = `select exists (select 1 from decisions_documents() where id = $1)`
	if err := tx.QueryRow(ctx, owedToDecisionsStep, artifact.ID).Scan(&owed); err != nil {
		return fmt.Errorf("read whether the decisions step owes %s: %w", artifact.ID, err)
	}
	if !owed {
		return nil
	}
	return errorf(code, "artifact %s (%s) is not deletable: the decisions step has not yet moved it into the spec", artifact.Slug, artifact.Name)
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
	return fmt.Sprintf("artifact %s (%s) was deleted by %s %s at %s",
		refusal.artifact.Slug, refusal.artifact.Name, by.Kind, by.ID,
		refusal.artifact.DeletedAt.UTC().Format(time.RFC3339))
}

func (refusal *artifactDeletedRefusal) body(code string, restoreEnabled bool) artifactDeletedBody {
	var suffix string
	switch {
	case restoreEnabled:
		suffix = "; dispatch artifact-restore brings it back"
	case refusal.artifact.Project != "":
		suffix = "; " + documentDeleteOffReason(refusal.artifact.Project)
	}
	return artifactDeletedBody{
		Code: code, DeletedAt: *refusal.artifact.DeletedAt, DeletedBy: refusal.artifact.DeletedBy.Recorded(),
		Error: refusal.Error() + suffix,
	}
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
	if err := refuseClosed(open, refusedWhenClosed); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if refusal := artifactRowIsUntouched(artifact); refusal != nil {
		s.writeHandlerError(w, r, refusal)
		return
	}
	if refusal := decisionsDocumentDeleteRefusal(ctx, tx, artifact, apicode.ArtifactNotUntouched); refusal != nil {
		s.writeHandlerError(w, r, refusal)
		return
	}
	if err := docs.LockDocumentRoom(ctx, tx, artifact.ID); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if refusal := artifactIsUntouched(ctx, tx, artifact); refusal != nil {
		s.writeHandlerError(w, r, refusal)
		return
	}
	fits := graphstore.AddressFits(artifact.RefKey)
	var held, lensed bool
	var removedAt time.Time
	var marks []graphstore.Tuple
	if fits {
		var err error
		if _, held, err = graphstore.ReadNode[graphstore.NoAttributes](ctx, tx, graphstore.KindArtifact, artifact.RefKey); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if removedAt, err = graphstore.StatementTime(ctx, tx, graphstore.KindArtifact, artifact.RefKey); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if !held && !removedAt.After(artifact.CreatedAt) {
			removedAt = artifact.CreatedAt.Add(time.Microsecond)
		}
		if held {
			if marks, err = graphstore.CurrentOut(ctx, tx, graphstore.KindArtifact, artifact.RefKey, []string{graphstore.TupleChangedByRun}); err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
		}
		placed, err := graphstore.CurrentIn(ctx, tx, graphstore.KindArtifact, artifact.RefKey, []string{graphstore.TuplePartOf})
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		lensed = slices.ContainsFunc(placed, func(tuple graphstore.Tuple) bool { return tuple.FromKind == graphstore.KindLens })
	}
	for _, clear := range artifactRemovalClears(artifact) {
		if _, err := tx.Exec(ctx, clear.statement, clear.args...); err != nil {
			s.writeHandlerError(w, r, fmt.Errorf("clear the %s of the removed document: %w", clear.what, err))
			return
		}
	}
	if err := refs.ForgetDocument(ctx, tx, artifact.ID); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	var goneNode graphstore.Uncaused
	if fits {
		if !held {
			made := graphstore.ArtifactNode(artifact.RefKey, artifact.Project, deref(artifact.SessionID), artifact.CreatedBy, artifact.CreatedAt)
			if err := graphstore.Write(ctx, tx, []graphstore.Node{made}, nil); err != nil {
				s.writeHandlerError(w, r, fmt.Errorf("write the node of the removed document %s: %w", artifact.ID, err))
				return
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
		if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
			graphstore.QueueNodes(b, goneNode)
			return nil
		}); err != nil {
			s.writeHandlerError(w, r, fmt.Errorf("state the node of the removed document %s gone: %w", artifact.ID, err))
			return
		}
	}
	if _, err := tx.Exec(ctx, `delete from artifacts where id = $1`, artifact.ID); err != nil {
		s.writeHandlerError(w, r, fmt.Errorf("remove the document %s: %w", artifact.ID, err))
		return
	}
	if lensed {
		lenses, err := refs.StaleLensesOn(ctx, tx, artifact.RefKey)
		if err == nil {
			_, err = graphstore.WriteState(ctx, tx, lenses, graphstore.StateGone, removedAt.UTC(), actor)
		}
		if err != nil {
			s.writeHandlerError(w, r, fmt.Errorf("state the lenses on the removed document %s gone: %w", artifact.ID, err))
			return
		}
	}
	if err := docs.AnnounceDocumentRemoved(ctx, tx, artifact.ID); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	event, err := s.appendCausingEvent(ctx, tx, ownerForArtifact(artifact).event(
		"artifact.removed", actor, map[string]any{"artifact": artifact},
	), goneNode)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := commitUnderBound(ctx, tx); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.publish(ctx, event)
	if err := s.deps.Docs.Evict(context.WithoutCancel(ctx), artifact.ID); err != nil {
		slog.Error("dispatch: close the editor room of a removed document", "artifact", artifact.ID, "error", err)
	}
	w.WriteHeader(http.StatusNoContent)
}

func artifactRowIsUntouched(artifact model.Artifact) error {
	switch {
	case artifact.Kind != "doc":
		return artifactNotUntouched(artifact, fmt.Sprintf("it is not a document (kind %s)", artifact.Kind))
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
	refuse := func(reason string) error {
		if role := documentRoleOf(artifact); role != "" {
			return artifactNotUntouched(artifact, "it plays the "+role+" role")
		}
		return artifactNotUntouched(artifact, reason+"; "+documentDeleteOffReason(artifact.Project))
	}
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
		return refuse("it holds writing")
	case madeWithContent:
		return refuse("its first version is not empty")
	case versionCount > 1:
		return refuse("it holds more than one version")
	case versionCount != 1:
		return refuse("it holds no version at all")
	}
	var unsettled bool
	if err := tx.QueryRow(ctx, `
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
	cited, err := refs.DocumentIsCited(ctx, tx, artifact.ID, artifact.RefKey)
	if err != nil {
		return err
	}
	if cited {
		return refuse("something in Dispatch links to it")
	}
	return nil
}

func artifactNotUntouched(artifact model.Artifact, reason string) error {
	return errorf(apicode.ArtifactNotUntouched,
		"artifact %s (%s) is not untouched: %s",
		artifact.Slug, artifact.Name, reason)
}

func projectDocumentRemovalRefusal(artifact model.Artifact) error {
	return errorf(apicode.ArtifactProjectDocument,
		"artifact %s (%s) is not removed: %s",
		artifact.Slug, artifact.Name, documentDeleteOffReason(artifact.Project))
}

func restoreNotAvailable(artifact model.Artifact) error {
	return errorf(apicode.RestoreNotAvailable,
		"artifact %s (%s) is not restored: %s", artifact.Slug, artifact.Name, documentDeleteOffReason(artifact.Project))
}

func documentDeleteOffReason(project string) string {
	return "document delete and restore are off for project " + project + " (Dispatch flag document_delete)"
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
