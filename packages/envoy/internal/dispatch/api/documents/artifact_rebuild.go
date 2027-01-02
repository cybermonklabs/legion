package documents

import (
	"context"
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchops/documents"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (s *Server) rebuildArtifact(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	var input documents.RebuildArtifactInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	report, err := s.rebuildDocument(r.Context(), r.Header, r.PathValue("id"), actor, input)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, report)
}

func (s *Server) rebuildDocument(ctx context.Context, headers http.Header, id string, actor model.Actor, input documents.RebuildArtifactInput) (docs.RebuildReport, error) {
	artifact, err := s.liveDocument(ctx, id, apicode.NotDocument)
	if err != nil {
		return docs.RebuildReport{}, err
	}
	documentkit.Of(s.Server).PauseContentWrite(ctx, artifact.ID)
	if input.Markdown != nil {
		if ctx, err = documentkit.Of(s.Server).DocumentWriterContext(ctx); err != nil {
			return docs.RebuildReport{}, err
		}
	}
	eventOwner := core.OwnerForArtifact(artifact)
	tx, err := s.BeginInTurn(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if err := store.LockOwner(ctx, tx, *store.OwnerOf(eventOwner.IssueKey, eventOwner.ArtifactID)); err != nil {
			return err
		}
		if _, err := core.LoadArtifactRowByID(ctx, tx, artifact.ID); err != nil {
			return err
		}
		if err := core.ClaimDocument(tx, artifact); err != nil || input.Markdown == nil {
			return err
		}
		return documentkit.RequirePlanDocumentWriteBy(ctx, headers, tx, artifact, actor)
	})
	if err != nil {
		return docs.RebuildReport{}, err
	}
	defer tx.Rollback(ctx)
	documentCtx, ledger := s.Deps.Docs.Join(ctx, tx)
	defer ledger.Discard()
	report, written, err := s.Deps.Docs.RebuildDocument(documentCtx, artifact.ID, input.Markdown, actor, DocumentPrecondition(nil, input.DeleteCount))
	if errors.Is(err, docs.ErrDocumentLoads) {
		return docs.RebuildReport{}, core.Errorf(apicode.DocumentLoads, "%s", err)
	}
	if errors.Is(err, docs.ErrDocumentDeleted) {
		if refusal := RefuseDeletedUnderOwnerLock(ctx, tx, artifact.ID); refusal != nil {
			err = refusal
		}
	}
	if err != nil {
		return docs.RebuildReport{}, err
	}
	var published []*model.Event
	if written.Wrote {
		event, err := documentkit.Of(s.Server).CommitArtifactVersionEvent(ledger, eventOwner, actor, artifact.ID, artifact.Name, written, nil)
		if err != nil {
			return docs.RebuildReport{}, err
		}
		published = append(published, event)
	}
	if err := ledger.Commit(ctx); err != nil {
		return docs.RebuildReport{}, err
	}
	s.PublishAt(ctx, ledger.CommittedAt(), core.AppendedEvents(published...)...)
	return report, nil
}
