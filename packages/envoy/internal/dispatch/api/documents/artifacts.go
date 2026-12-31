package documents

import (
	"context"

	"errors"

	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"

	"github.com/sjawhar/envoy/internal/dispatch/docs"

	"github.com/sjawhar/envoy/internal/dispatch/model"

	"github.com/sjawhar/envoy/internal/dispatch/store"

	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

func (s *Server) listArtifacts(w http.ResponseWriter, r *http.Request) {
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

func (s *Server) listLatestIssueArtifacts(w http.ResponseWriter, r *http.Request, includeDeleted bool) {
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

func (s *Server) uploadArtifact(w http.ResponseWriter, r *http.Request) {
	issueKey := r.PathValue("key")
	s.UploadArtifactFor(w, r, core.ArtifactTarget{IssueKey: &issueKey})
}

func (s *Server) getArtifactTextByID(w http.ResponseWriter, r *http.Request) {
	s.WriteArtifactText(w, r, textNotFound)
}

func textNotFound(err error) error {
	if !core.IsArtifactNotFound(err) && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	return core.Errorf(apicode.ArtifactTextNotFound, "%s", textNotFoundMessage)
}

const textNotFoundMessage = "This document was removed. Edits saved in this browser are kept: reload, then open the Inbox to copy or discard them."

func (s *Server) getArtifactBlockPath(w http.ResponseWriter, r *http.Request) {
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

func (s *Server) versionHoldsBytes(ctx context.Context, artifactID string, number int) (bool, error) {
	var holds bool
	if err := s.Deps.Store.Pool.QueryRow(ctx, `
		select content is not null or sha256 is not null from artifact_versions
		where artifact_id = $1::uuid and number = $2
	`, artifactID, number).Scan(&holds); err != nil {
		return false, err
	}
	return holds, nil
}

const issueArtifactsWithDeletedStatement = `
		select ` + docs.ArtifactColumns + `
		from artifacts` + docs.ArtifactDeletionJoin + ` where issue_key = $1 and not exists (select 1 from artifact_retirements r where r.artifact_id = artifacts.id) order by created_at, id
	`

func (s *Server) loadArtifacts(ctx context.Context, q core.Queryer, issueKey string, includeDeleted bool) ([]model.Artifact, error) {
	statement := core.IssueArtifactsStatement
	if includeDeleted {
		statement = issueArtifactsWithDeletedStatement
	}
	return core.ListedArtifacts(ctx, q, statement, issueKey)
}

func resolveDocumentReference[T any](
	ctx context.Context,
	s *core.Server,
	q core.Queryer,
	target core.ArtifactTarget,
	reference string,
	bySlug func(slug string) (T, error),
	byID func(id string) (T, error),
) (T, error) {
	return core.ResolveDocumentReferenceMatch(ctx, s, q, target, reference, bySlug, func(matched model.Artifact) (T, error) {
		return byID(matched.ID)
	})
}

func (s *Server) beginArtifactWrite(w http.ResponseWriter, r *http.Request) (pgx.Tx, model.Artifact, core.ArtifactTarget, bool) {
	tx, artifact, target, _, ok := s.openArtifactWrite(w, r, false)
	return tx, artifact, target, ok
}

func (s *Server) openArtifactWrite(w http.ResponseWriter, r *http.Request, markWrite bool) (pgx.Tx, model.Artifact, core.ArtifactTarget, bool, bool) {
	artifact, err := core.LoadArtifactRowByID(r.Context(), s.Deps.Store.Pool, r.PathValue("id"))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return nil, model.Artifact{}, core.ArtifactTarget{}, false, false
	}
	return s.lockArtifactWrite(w, r, artifact, markWrite)
}

func (s *Server) lockArtifactWrite(w http.ResponseWriter, r *http.Request, artifact model.Artifact, markWrite bool) (pgx.Tx, model.Artifact, core.ArtifactTarget, bool, bool) {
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
		if open, err = IssueArtifactWriteOpen(ctx, *artifact.IssueKey, core.LockedOwnerRead(tx), markWrite); err != nil {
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
	locked, err := ArtifactWriteRow(ctx, tx, artifact.ID, markWrite)
	if err != nil {
		return refused(err)
	}
	return tx, locked, target, open, true
}

func IssueArtifactWriteOpen(ctx context.Context, issueKey string, read core.OwnerRead, markWrite bool) (bool, error) {
	_, open, err := core.OwnerStatus(ctx, core.IssueOwner(issueKey), read, core.ReadsDeleted)
	if err != nil || markWrite {
		return open, err
	}
	return open, core.RefuseClosed(open, core.RefusedWhenClosed)
}

func ArtifactWriteRow(ctx context.Context, q core.Queryer, id string, markWrite bool) (model.Artifact, error) {
	locked, err := core.LoadArtifactRowByID(ctx, q, id)
	if err != nil || markWrite {
		return locked, err
	}
	return locked, core.ArtifactDeletedError(locked)
}
