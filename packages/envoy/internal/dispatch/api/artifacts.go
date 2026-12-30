package api

import (
	"context"

	"errors"

	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"

	"github.com/sjawhar/envoy/internal/dispatch/docs"

	"github.com/sjawhar/envoy/internal/dispatch/model"

	"github.com/sjawhar/envoy/internal/dispatch/store"

	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

func (s *server) listArtifacts(w http.ResponseWriter, r *http.Request) {
	includeDeleted, ok := core.IncludeDeletedQuery(w, r)
	if !ok {
		return
	}
	latest, err := core.SingleReadForm(r.URL.Query()["versions"], "versions", "latest")
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	var shape core.ReadShape
	shape.Flag("include_deleted", includeDeleted)
	if latest {
		shape.Members = append(shape.Members, core.ReadShapeMember{Name: "versions", Value: "latest"})
	}
	core.NoteReadShape(r.Context(), shape)
	if latest {
		s.listLatestIssueArtifacts(w, r, includeDeleted)
		return
	}
	artifacts, err := s.loadArtifacts(r.Context(), s.Deps.Store.Pool, r.PathValue("key"), includeDeleted)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	reader := s.ReadDisplayTrees(r.Context(), texttrees.Wanted(r))
	reads := core.ArtifactReads(r.Context(), artifacts, reader)
	reader.Resolve()
	core.ApprovalsAtTheCut(r.Context(), artifacts)
	core.WriteJSON(w, http.StatusOK, reads)
}

func (s *server) listLatestIssueArtifacts(w http.ResponseWriter, r *http.Request, includeDeleted bool) {
	ctx, pool := r.Context(), s.Deps.Store.Pool
	statement := core.IssueArtifactsStatement
	if includeDeleted {
		statement = issueArtifactsWithDeletedStatement
	}
	rows, err := pool.Query(ctx, statement, r.PathValue("key"))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	artifacts, err := core.CollectArtifacts(rows)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	counts := make(map[string]int, len(artifacts))
	batch := &pgx.Batch{}
	apply := core.QueueLatestArtifactDetails(ctx, batch, core.ArtifactPointers(artifacts), counts)
	if batch.Len() > 0 {
		if err := pool.SendBatch(ctx, batch).Close(); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	apply()
	core.ApprovalsAtTheCut(ctx, artifacts)
	reader := s.ReadDisplayTrees(ctx, texttrees.Wanted(r))
	reads := core.ArtifactReadsWithVersionCounts(ctx, artifacts, counts, reader)
	reader.Resolve()
	core.WriteJSON(w, http.StatusOK, reads)
}

func (s *server) uploadArtifact(w http.ResponseWriter, r *http.Request) {
	issueKey := r.PathValue("key")
	s.UploadArtifactFor(w, r, core.ArtifactTarget{IssueKey: &issueKey})
}

// refuseUploadToAClosedIssue answers an upload to an issue that is closed, or missing, with the
// answers. A request whose run withinGoingRun refused and left to its key (goingRunRefused) goes on
func (s *server) refuseUploadToAClosedIssue(route core.ApiRoute, handler http.HandlerFunc) http.HandlerFunc {
	mounted := route
	return func(w http.ResponseWriter, r *http.Request) {
		if _, refused := r.Context().Value(goingRunRefusedKey{}).(goingRunRefused); refused {
			handler(w, r)
			return
		}
		requestKey, keyed, err := core.RequestKeyHeader(r)
		if keyed && err != nil {
			handler(w, r)
			return
		}
		actor, human, ok := s.AdmittedCaller(w, r)
		if !ok {
			return
		}
		readable, refusal := s.closedOwnerRefusal(r.Context(), s.Deps.Store.Pool, func(ctx context.Context) (model.Viewer, error) { return s.ViewerAt(ctx, actor) }, &mounted, r)
		if refusal == nil && !readable {
			refusal = pgx.ErrNoRows
		}
		if refusal == nil {
			handler(w, r)
			return
		}
		if core.RequestAPIVersion(r) == core.ApiV2 && errors.Is(refusal, pgx.ErrNoRows) {
			refusal = core.Errorf(apicode.IssueNotFound, "no issue %s", r.PathValue("key"))
		}
		var ownerRefusal *apicode.Refused
		if keyed && errors.As(refusal, &ownerRefusal) && refusedStatus(ownerRefusal, r) < http.StatusInternalServerError {
			invocation, err := parseInvocation(r)
			if err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
			login := requestKeyLogin(actor, human)
			storageKey, found, err := s.resolveInvocationKey(r.Context(), login, invocation, requestKey.Logical)
			if err != nil {
				requestKey.Echo(w)
				s.WriteHandlerError(w, r, err)
				return
			}
			answers, failed := false, false
			if found {
				answers, failed = s.lookUpRequestKeyAnswers(r.Context(), w, r, login, storageKey, requestKey)
			}
			if failed {
				return
			}
			if answers {
				handler(w, r)
				return
			}
		}
		s.WriteHandlerError(w, r, refusal)
	}
}

func (s *server) closedOwnerRefusal(ctx context.Context, q core.Queryer, viewer func(context.Context) (model.Viewer, error), route *core.ApiRoute, path core.PathValues) (readable bool, err error) {
	if !route.RefusesClosedOwner {
		return true, nil
	}
	key := path.PathValue("key")
	project, _, err := core.IssueProject(asof.WithoutCut(ctx), q, key)
	if err != nil {
		return false, err
	}
	if project != "" {
		reads, err := viewer(ctx)
		if err != nil {
			return false, err
		}
		if !core.ViewerReads(reads, project) {
			return false, nil
		}
	}
	_, open, err := core.OwnerStatus(ctx, core.IssueOwner(key), core.PooledOwnerRead(q), core.RefusesDeleted)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return false, nil
	case err != nil:
		return false, err
	}
	return true, core.RefuseClosed(open, core.RefusedWhenClosed)
}

func (s *server) getArtifactTextByID(w http.ResponseWriter, r *http.Request) {
	s.WriteArtifactText(w, r, textNotFound)
}

func textNotFound(err error) error {
	if !core.IsArtifactNotFound(err) && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	return core.Errorf(apicode.ArtifactTextNotFound, "%s", textNotFoundMessage)
}

const textNotFoundMessage = "This document was removed. Edits saved in this browser are kept: reload, then open the Inbox to copy or discard them."

func varyOnAsks(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Add("Vary", contracts.DispatchAsksHeader)
		handler(w, r)
	}
}

func (s *server) getArtifactBlockPath(w http.ResponseWriter, r *http.Request) {
	artifact, err := s.LoadArtifactForRequest(r.Context(), s.Deps.Store.Pool, r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if artifact.Kind != "doc" {
		core.WriteError(w, r, apicode.NotDocument, "artifact is not a document")
		return
	}
	path, err := s.Deps.Docs.BlockPath(r.Context(), artifact.ID, r.PathValue("block_id"))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, path)
}

func (s *server) versionHoldsBytes(ctx context.Context, artifactID string, number int) (bool, error) {
	var holds bool
	if err := s.Deps.Store.Pool.QueryRow(ctx, `
		select content is not null or sha256 is not null from artifact_versions
		where artifact_id = $1::uuid and number = $2
	`, artifactID, number).Scan(&holds); err != nil {
		return false, err
	}
	return holds, nil
}

const issueDocumentsStatement = `select ` + docs.ArtifactColumns + core.LiveIssueArtifactsWhere + ` and artifacts.kind = 'doc' order by created_at, id`

const issueArtifactCountStatement = `select count(*) ` + core.LiveIssueArtifactsWhere

const issueArtifactsWithDeletedStatement = `
		select ` + docs.ArtifactColumns + `
		from artifacts` + docs.ArtifactDeletionJoin + ` where issue_key = $1 and not exists (select 1 from artifact_retirements r where r.artifact_id = artifacts.id) order by created_at, id
	`

func (s *server) loadArtifacts(ctx context.Context, q core.Queryer, issueKey string, includeDeleted bool) ([]model.Artifact, error) {
	statement := core.IssueArtifactsStatement
	if includeDeleted {
		statement = issueArtifactsWithDeletedStatement
	}
	return core.ListedArtifacts(ctx, q, statement, issueKey)
}

func resolveDocumentReference[T any](
	ctx context.Context,
	s *server,
	q core.Queryer,
	target core.ArtifactTarget,
	reference string,
	bySlug func(slug string) (T, error),
	byID func(id string) (T, error),
) (T, error) {
	return core.ResolveDocumentReferenceMatch(ctx, s.Server, q, target, reference, bySlug, func(matched model.Artifact) (T, error) {
		return byID(matched.ID)
	})
}

func (s *server) beginArtifactWrite(w http.ResponseWriter, r *http.Request) (pgx.Tx, model.Artifact, core.ArtifactTarget, bool) {
	tx, artifact, target, _, ok := s.openArtifactWrite(w, r, false)
	return tx, artifact, target, ok
}

func (s *server) openArtifactWrite(w http.ResponseWriter, r *http.Request, markWrite bool) (pgx.Tx, model.Artifact, core.ArtifactTarget, bool, bool) {
	artifact, err := core.LoadArtifactRowByID(r.Context(), s.Deps.Store.Pool, r.PathValue("id"))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return nil, model.Artifact{}, core.ArtifactTarget{}, false, false
	}
	return s.lockArtifactWrite(w, r, artifact, markWrite)
}

func (s *server) lockArtifactWrite(w http.ResponseWriter, r *http.Request, artifact model.Artifact, markWrite bool) (pgx.Tx, model.Artifact, core.ArtifactTarget, bool, bool) {
	ctx := r.Context()
	tx, err := s.Begin(ctx)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return nil, model.Artifact{}, core.ArtifactTarget{}, false, false
	}
	refused := func(err error) (pgx.Tx, model.Artifact, core.ArtifactTarget, bool, bool) {
		_ = tx.Rollback(ctx)
		s.WriteHandlerError(w, r, err)
		return nil, model.Artifact{}, core.ArtifactTarget{}, false, false
	}
	var target core.ArtifactTarget
	open := true
	switch {
	case artifact.IssueKey != nil:
		target = core.ArtifactTarget{IssueKey: artifact.IssueKey}
		if open, err = issueArtifactWriteOpen(ctx, *artifact.IssueKey, core.LockedOwnerRead(tx), markWrite); err != nil {
			return refused(err)
		}
	case artifact.Project != "":
		target = core.ArtifactTarget{Project: artifact.Project}
		if err := docs.LockProjectArtifacts(ctx, tx, artifact.Project); err != nil {
			return refused(err)
		}
		if err := store.LockOwner(ctx, tx, store.ArtifactOwner(artifact.ID)); err != nil {
			return refused(err)
		}
	}
	locked, err := artifactWriteRow(ctx, tx, artifact.ID, markWrite)
	if err != nil {
		return refused(err)
	}
	return tx, locked, target, open, true
}

func issueArtifactWriteOpen(ctx context.Context, issueKey string, read core.OwnerRead, markWrite bool) (bool, error) {
	_, open, err := core.OwnerStatus(ctx, core.IssueOwner(issueKey), read, core.ReadsDeleted)
	if err != nil || markWrite {
		return open, err
	}
	return open, core.RefuseClosed(open, core.RefusedWhenClosed)
}

func artifactWriteRow(ctx context.Context, q core.Queryer, id string, markWrite bool) (model.Artifact, error) {
	locked, err := core.LoadArtifactRowByID(ctx, q, id)
	if err != nil || markWrite {
		return locked, err
	}
	return locked, core.ArtifactDeletedError(locked)
}

func (s *server) quiesceDocuments(w http.ResponseWriter, r *http.Request) {
	s.RunTestHookEverywhere(w, r, core.TestHookCall{Hook: core.HookQuiesceDocuments})
}
