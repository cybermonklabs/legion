package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type rebuildArtifactInput struct {
	Markdown    *string `json:"markdown"`
	DeleteCount *int64  `json:"delete_count" minimum:"0" description:"The document's count of deletes (the delete_count its text read answers) the supplied markdown was made at; absent is 0. Supplied markdown made at another count is refused 409 and stores nothing. A rebuild from the latest saved version stores no caller's text and is not judged by it."`
}

func (s *server) rebuildArtifact(w http.ResponseWriter, r *http.Request) {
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

func (s *server) rebuildDocument(w http.ResponseWriter, r *http.Request, actor model.Actor, input rebuildArtifactInput) {
	artifact, err := s.LoadArtifactForRequest(r.Context(), s.Deps.Store.Pool, r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if artifact.Kind != "doc" {
		core.WriteError(w, r, apicode.NotDocument, "artifact is not a document")
		return
	}
	s.PauseContentWrite(r.Context(), artifact.ID)
	if input.Markdown != nil {
		var ok bool
		if r, ok = s.WithDocumentWriter(w, r); !ok {
			return
		}
	}
	tx, err := s.Begin(r.Context())
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	if input.Markdown != nil && artifact.IssueKey != nil {
		if err := store.LockOwner(r.Context(), tx, store.IssueOwner(*artifact.IssueKey)); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if err := s.RequirePlanDocumentWrite(r, tx, artifact, actor); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	documentCtx, ledger := s.Deps.Docs.Join(r.Context(), tx)
	defer ledger.Discard()
	report, written, err := s.Deps.Docs.RebuildDocument(documentCtx, artifact.ID, input.Markdown, actor, core.DocumentPrecondition(nil, input.DeleteCount))
	if errors.Is(err, docs.ErrDocumentLive) {
		core.WriteError(w, r, apicode.DocumentLive, err.Error())
		return
	}
	if errors.Is(err, docs.ErrDocumentLoads) {
		core.WriteError(w, r, apicode.DocumentLoads, err.Error())
		return
	}
	if errors.Is(err, docs.ErrDocumentDeleted) {
		if refusal := core.RefuseDeletedUnderOwnerLock(r.Context(), tx, artifact.ID); refusal != nil {
			err = refusal
		}
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	var published []*model.Event
	if written.Wrote {
		event, err := s.CommitArtifactVersionEvent(ledger, core.OwnerForArtifact(artifact), actor, artifact.ID, artifact.Name, written, nil)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		published = append(published, event)
	}
	if err := ledger.Commit(r.Context()); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.Publish(r.Context(), core.AppendedEvents(published...)...)
	routing.WriteJSON(w, http.StatusOK, report)
}

func (s *server) injectArtifactSchemaFailure(w http.ResponseWriter, r *http.Request) {
	s.injectArtifactForTest(w, r, s.Deps.Docs.InjectSchemaInvalidForTest)
}

func (s *server) injectArtifactNewerContent(w http.ResponseWriter, r *http.Request) {
	s.injectArtifactForTest(w, r, s.Deps.Docs.InjectUnknownElementForTest)
}

func (s *server) injectArtifactEmptiedTask(w http.ResponseWriter, r *http.Request) {
	s.injectArtifactForTest(w, r, s.Deps.Docs.InjectEmptiedTaskForTest)
}

func (s *server) injectArtifactForTest(w http.ResponseWriter, r *http.Request, inject func(ctx context.Context, artifactID string) error) {
	artifact, err := s.LoadArtifactForRequest(r.Context(), s.Deps.Store.Pool, r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if artifact.Kind != "doc" {
		core.WriteError(w, r, apicode.NotDocument, "artifact is not a document")
		return
	}
	if err := inject(r.Context(), artifact.ID); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
