package documents

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/documents"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

func (s *Server) getArtifactTextByID(w http.ResponseWriter, r *http.Request) {
	core.DeclareReadBoundAtCut(w, r, artifactTextAtCutReadBound)
	s.WriteArtifactText(w, r, textNotFound)
}

func textNotFound(err error) error {
	if !documentkit.IsArtifactNotFound(err) && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	return core.Errorf(apicode.ArtifactTextNotFound, "%s", textNotFoundMessage)
}

const textNotFoundMessage = "This document was removed. Edits saved in this browser are kept: reload, then open the Inbox to copy or discard them."

func (s *Server) getArtifactBlockPath(w http.ResponseWriter, r *http.Request) {
	artifact, err := documentkit.Of(s.Server).LoadArtifactRowForRequest(r.Context(), s.Deps.Store.Pool, r)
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
	routing.WriteJSON(w, http.StatusOK, path)
}

func (s *Server) GetArtifactText(w http.ResponseWriter, r *http.Request) {
	s.WriteArtifactText(w, r, func(err error) error { return err })
}

type OutsideSchemaText = documents.OutsideSchemaText

func (s *Server) WriteArtifactText(w http.ResponseWriter, r *http.Request, notFound func(error) error) {
	withBlocks := r.URL.Query().Get("blocks") == "true"
	var shape core.ReadShape
	shape.Flag("blocks", withBlocks)
	core.NoteReadShape(r.Context(), shape)
	artifact, err := documentkit.Of(s.Server).LoadArtifactRowForRequest(r.Context(), s.Deps.Store.Pool, r)
	if err != nil {
		s.WriteHandlerError(w, r, notFound(err))
		return
	}
	if artifact.Kind != "doc" {
		core.WriteError(w, r, apicode.NotDocument, "artifact is not a document")
		return
	}
	answer, err := s.artifactTextBody(r, artifact.ID, withBlocks)
	var outside *docs.OutsideSchemaError
	if errors.As(err, &outside) {
		s.writeOutsideSchemaText(w, r, &core.OutsideSchemaDocument{ArtifactID: artifact.ID, Cause: outside}, notFound)
		return
	}
	if err != nil {
		s.WriteHandlerError(w, r, notFound(err))
		return
	}
	if answer.DeleteCount, err = s.documentDeleteCount(r.Context(), artifact.ID); err != nil {
		s.WriteHandlerError(w, r, notFound(err))
		return
	}
	if texttrees.Wanted(r) {
		reader := s.ReadDisplayTrees(r.Context(), true)
		reader.Text(&answer.MarkdownTree, answer.Markdown)
		documentkit.ShapeTextAsks(reader, answer.Asks)
		reader.Resolve()
	}
	routing.WriteJSON(w, http.StatusOK, answer)
}

func (s *Server) writeOutsideSchemaText(w http.ResponseWriter, r *http.Request, outside *core.OutsideSchemaDocument, notFound func(error) error) {
	body, err := s.outsideSchemaText(r.Context(), outside)
	if err != nil {
		s.WriteHandlerError(w, r, notFound(err))
		return
	}
	core.WriteBody(w, r, apicode.DocSchema, 0, func(name string) any {
		body.Code = name
		return body
	})
	s.LogHandlerError(r, slog.LevelWarn, "dispatch: API document outside Proof schema", outside.Cause)
}

func (s *Server) outsideSchemaText(ctx context.Context, outside *core.OutsideSchemaDocument) (OutsideSchemaText, error) {
	body := OutsideSchemaText{DeleteCount: outside.DeleteCount, Error: outside.Error()}
	if body.DeleteCount != nil {
		return body, nil
	}
	var err error
	body.DeleteCount, err = s.documentDeleteCount(ctx, outside.ArtifactID)
	return body, err
}

func (s *Server) artifactTextBody(r *http.Request, artifactID string, withBlocks bool) (documentkit.ArtifactText, error) {
	return documentkit.Of(s.Server).DocumentText(r.Context(), artifactID, "", withBlocks, !documentkit.ReadsAsks(r.Header))
}

func (s *Server) documentDeleteCount(ctx context.Context, artifactID string) (*int64, error) {
	var deletes int64
	if err := s.StoreOf(ctx).Pool.QueryRow(ctx, `
		select coalesce(d.delete_count, 0) from artifacts a left join artifact_deletions d on d.artifact_id = a.id where a.id = $1
	`, artifactID).Scan(&deletes); err != nil {
		return nil, fmt.Errorf("read the document's count of deletes: %w", err)
	}
	return &deletes, nil
}

func (s *Server) GetArtifactBlocks(w http.ResponseWriter, r *http.Request) {
	artifact, err := documentkit.Of(s.Server).LoadArtifactRowForRequest(r.Context(), s.Deps.Store.Pool, r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if artifact.Kind != "doc" {
		core.WriteError(w, r, apicode.NotDocument, "artifact is not a document")
		return
	}
	blocks, err := documentkit.Of(s.Server).DocumentBlocks(r.Context(), artifact.ID, "")
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, blocks)
}
