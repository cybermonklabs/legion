package documents

import (
	"context"
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type rebuildArtifactInput struct {
	Markdown    *string `json:"markdown"`
	DeleteCount *int64  `json:"delete_count" minimum:"0" description:"The document's count of deletes (the delete_count its text read answers) the supplied markdown was made at; absent is 0. Supplied markdown is refused 409 DOCUMENT_DELETED_SINCE_READ when made at a count below the document's, and 400 DELETE_COUNT_NOT_READ when it names a count above it, which no read printed. From a page of an earlier build, either is refused 409 EARLIER_PAGE_REFUSED. No refusal stores anything. A rebuild with no markdown stores no caller's text and is not judged by it."`
}

func (s *Server) rebuildArtifact(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	var input rebuildArtifactInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.rebuildDocument(w, r, actor, input)
}

func (s *Server) rebuildDocument(w http.ResponseWriter, r *http.Request, actor model.Actor, input rebuildArtifactInput) {
	artifact, err := documentkit.Of(s.Server).LoadArtifactRowForRequest(r.Context(), s.Deps.Store.Pool, r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if artifact.Kind != "doc" {
		core.WriteError(w, r, apicode.NotDocument, "artifact is not a document")
		return
	}
	documentkit.Of(s.Server).PauseContentWrite(r.Context(), artifact.ID)
	if input.Markdown != nil {
		var ok bool
		if r, ok = documentkit.Of(s.Server).WithDocumentWriter(w, r); !ok {
			return
		}
	}
	eventOwner := core.OwnerForArtifact(artifact)
	tx, err := s.BeginInTurn(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
		if err := store.LockOwner(ctx, tx, *store.OwnerOf(eventOwner.IssueKey, eventOwner.ArtifactID)); err != nil {
			return err
		}
		if _, err := core.LoadArtifactRowByID(ctx, tx, artifact.ID); err != nil {
			return err
		}
		if err := core.ClaimDocument(tx, artifact); err != nil || input.Markdown == nil {
			return err
		}
		return documentkit.Of(s.Server).RequirePlanDocumentWrite(r, tx, artifact, actor)
	})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	documentCtx, ledger := s.Deps.Docs.Join(r.Context(), tx)
	defer ledger.Discard()
	report, written, err := s.Deps.Docs.RebuildDocument(documentCtx, artifact.ID, input.Markdown, actor, DocumentPrecondition(nil, input.DeleteCount))
	if errors.Is(err, docs.ErrDocumentLoads) {
		core.WriteError(w, r, apicode.DocumentLoads, err.Error())
		return
	}
	if errors.Is(err, docs.ErrDocumentDeleted) {
		if refusal := RefuseDeletedUnderOwnerLock(r.Context(), tx, artifact.ID); refusal != nil {
			err = refusal
		}
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	var published []*model.Event
	if written.Wrote {
		event, err := documentkit.Of(s.Server).CommitArtifactVersionEvent(ledger, eventOwner, actor, artifact.ID, artifact.Name, written, nil)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		published = append(published, event)
	}
	if err := ledger.CommitReading(r.Context(), core.HandingOver(w, r, ledger, nil, func() core.WriteAnswer {
		return core.WriteAnswer{Status: http.StatusOK, Body: report, Events: core.AppendedEvents(published...)}
	})); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.PublishAt(r.Context(), ledger.CommittedAt(), core.AppendedEvents(published...)...)
	routing.WriteJSON(w, http.StatusOK, report)
}
