package documents

import (
	"context"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

func (s *Server) listArtifacts(w http.ResponseWriter, r *http.Request) {
	includeDeleted, ok := IncludeDeletedQuery(w, r)
	if !ok {
		return
	}
	latest, err := issuekit.SingleReadForm(r.URL.Query()["versions"], "versions", "latest")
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
	reads := ArtifactReads(r.Context(), artifacts, reader)
	reader.Resolve()
	ApprovalsAtTheCut(r.Context(), artifacts)
	routing.WriteJSON(w, http.StatusOK, reads)
}

func (s *Server) listLatestIssueArtifacts(w http.ResponseWriter, r *http.Request, includeDeleted bool) {
	ctx, pool := r.Context(), s.Deps.Store.Pool
	statement := documentkit.IssueArtifactsStatement
	if includeDeleted {
		statement = issueArtifactsWithDeletedStatement
	}
	rows, err := pool.Query(ctx, statement, r.PathValue("key"))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	artifacts, err := documentkit.CollectArtifacts(rows)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	counts := make(map[string]int, len(artifacts))
	batch := &pgx.Batch{}
	apply := documentkit.QueueLatestArtifactDetails(ctx, batch, documentkit.ArtifactPointers(artifacts), counts)
	if batch.Len() > 0 {
		if err := pool.SendBatch(ctx, batch).Close(); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	apply()
	ApprovalsAtTheCut(ctx, artifacts)
	reader := s.ReadDisplayTrees(ctx, texttrees.Wanted(r))
	reads := documentkit.ArtifactReadsWithVersionCounts(ctx, artifacts, counts, reader)
	reader.Resolve()
	routing.WriteJSON(w, http.StatusOK, reads)
}

//carry:part artifact_uploads.go

//carry:part artifact_text.go

//carry:part artifact_versions.go

const issueArtifactsWithDeletedStatement = `
		select ` + docs.ArtifactColumns + `
		from artifacts` + docs.ArtifactDeletionJoin + ` where issue_key = $1 and not exists (select 1 from artifact_retirements r where r.artifact_id = artifacts.id) order by created_at, id
	`

func (s *Server) loadArtifacts(ctx context.Context, q core.Queryer, issueKey string, includeDeleted bool) ([]model.Artifact, error) {
	statement := documentkit.IssueArtifactsStatement
	if includeDeleted {
		statement = issueArtifactsWithDeletedStatement
	}
	return ListedArtifacts(ctx, q, statement, issueKey)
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
	return documentkit.ResolveDocumentReferenceMatch(ctx, s, q, target, reference, bySlug, func(matched model.Artifact) (T, error) {
		return byID(matched.ID)
	})
}

func (s *Server) beginArtifactWrite(w http.ResponseWriter, r *http.Request) (pgx.Tx, model.Artifact, core.ArtifactTarget, bool) {
	tx, artifact, target, _, ok := s.openArtifactWrite(w, r, false)
	return tx, artifact, target, ok
}

func (s *Server) openArtifactWrite(w http.ResponseWriter, r *http.Request, markWrite bool) (pgx.Tx, model.Artifact, core.ArtifactTarget, bool, bool) {
	ctx := r.Context()
	artifact, err := core.LoadArtifactRowByID(ctx, s.Deps.Store.Pool, r.PathValue("id"))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return nil, model.Artifact{}, core.ArtifactTarget{}, false, false
	}
	var target core.ArtifactTarget
	switch {
	case artifact.IssueKey != nil:
		target.IssueKey = artifact.IssueKey
	case artifact.Project != "":
		target.Project = artifact.Project
	}
	var locked model.Artifact
	open := true
	tx, err := s.BeginInTurn(ctx, func(ctx context.Context, tx pgx.Tx) (err error) {
		switch {
		case target.IssueKey != nil:
			open, err = IssueArtifactWriteOpen(ctx, *target.IssueKey, core.LockedOwnerRead(tx), markWrite)
		case target.Project != "":
			if err = docs.LockProjectArtifacts(ctx, tx, target.Project); err == nil {
				err = store.LockOwner(ctx, tx, store.ArtifactOwner(artifact.ID))
			}
		}
		if err == nil {
			locked, err = ArtifactWriteRow(ctx, tx, artifact.ID, markWrite)
		}
		if err == nil && markWrite {
			err = core.ClaimDocument(tx, artifact)
		}
		return err
	})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return nil, model.Artifact{}, core.ArtifactTarget{}, false, false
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

func IncludeDeletedQuery(w http.ResponseWriter, r *http.Request) (includeDeleted, ok bool) {
	includeDeleted, present, valid := apiform.QueryBool(r.URL.Query(), "include_deleted", false, false)
	if present && !valid {
		core.WriteError(w, r, apicode.InvalidQuery, "include_deleted must be true or false")
		return false, false
	}
	return includeDeleted, true
}

//carry:part artifact_uploads.go

func (s *Server) GetArtifact(w http.ResponseWriter, r *http.Request) {
	artifact, err := documentkit.Of(s.Server).LoadArtifactForRequest(r.Context(), s.Deps.Store.Pool, r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	reader := s.ReadDisplayTrees(r.Context(), texttrees.Wanted(r))
	read := documentkit.ArtifactRead{Artifact: core.VisibleArtifactAttribution(r.Context(), artifact)}
	read.Shape(reader)
	reader.Resolve()
	documentkit.ApprovalAtTheCut(r.Context(), artifact.Approval, "")
	if artifact.Retired {
		w.Header().Set(contracts.DispatchDocumentRetiredHeader, contracts.DispatchDocumentRetiredValue)
	}
	routing.WriteJSON(w, http.StatusOK, read)
}

//carry:part artifact_text.go

//carry:part artifact_versions.go

//carry:part artifact_edits.go

func ListedArtifacts(ctx context.Context, q core.Queryer, query string, args ...any) ([]model.Artifact, error) {
	rows, err := q.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	artifacts, err := documentkit.CollectArtifacts(rows)
	if err != nil {
		return nil, err
	}
	if err := core.LoadArtifactDetails(ctx, q, documentkit.ArtifactPointers(artifacts)); err != nil {
		return nil, err
	}
	return artifacts, nil
}

func (s *Server) WriteArtifactList(w http.ResponseWriter, r *http.Request, query string, args ...any) {
	artifacts, err := ListedArtifacts(r.Context(), s.Deps.Store.Pool, query, args...)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	reader := s.ReadDisplayTrees(r.Context(), texttrees.Wanted(r))
	reads := ArtifactReads(r.Context(), artifacts, reader)
	reader.Resolve()
	ApprovalsAtTheCut(r.Context(), artifacts)
	routing.WriteJSON(w, http.StatusOK, reads)
}

func LoadArtifactHeads(ctx context.Context, q core.Queryer, artifacts []*model.Artifact) (map[string]documentkit.ArtifactHead, error) {
	heads := make(map[string]documentkit.ArtifactHead, len(artifacts))
	batch := &pgx.Batch{}
	apply := documentkit.QueueArtifactHeads(ctx, batch, artifacts, heads)
	if batch.Len() == 0 {
		return heads, nil
	}
	if err := q.SendBatch(ctx, batch).Close(); err != nil {
		return nil, err
	}
	apply()
	return heads, nil
}

func validateArtifactRequestRef(r *http.Request) error {
	if r.PathValue("key") != "" {
		return nil
	}
	_, err := core.ParseArtifactID(r.PathValue("id"))
	return err
}

func (s *Server) loadDocumentOfPath(ctx context.Context, q core.Queryer, path core.PathValues, owner routing.DocumentOwnerKind, pattern string) (model.Artifact, error) {
	return documentkit.Of(s.Server).DocumentOfPath(ctx, q, path, owner, pattern,
		documentkit.LoadArtifactRowAtSlug, core.LoadArtifactRowByID, documentkit.MatchedArtifactRow)
}

//carry:part artifact_versions.go

//carry:part artifact_uploads.go

//carry:part artifact_edits.go

func RefuseDeletedUnderOwnerLock(ctx context.Context, tx pgx.Tx, artifactID string) error {
	_, err := core.LiveArtifact(core.LoadArtifactRowByID(ctx, tx, artifactID))
	return err
}
