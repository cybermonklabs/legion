package documents

import (
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/documentkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/texttrees"
)

func QueueDocumentAskOwner(b *pgx.Batch, r *http.Request) (string, error) {
	id, err := core.SeenArtifactID(r.Context(), r.PathValue("id"))
	if err != nil {
		return "", err
	}
	b.Queue(core.ArtifactByIDStatement, id).QueryRow(func(row pgx.Row) error {
		artifact, err := core.ScanArtifactOrNotFound(row)
		if err != nil {
			return err
		}
		return core.RefuseNoProjectDocument(core.RequestAPIVersion(r), artifact)
	})
	return id, nil
}

func (s *Server) listArtifactComments(w http.ResponseWriter, r *http.Request) {
	who, ok := s.ActingReader(w, r)
	if !ok {
		return
	}
	owner, ok := documentkit.Of(s.Server).DocumentOwnerForHandler(w, r, core.ReadsDeleted)
	if !ok {
		return
	}
	issuekit.Of(s.Server).AnswerCommentList(w, r, who, owner, "", r.PathValue("id"))
}

func (s *Server) createArtifactComment(w http.ResponseWriter, r *http.Request) {
	owner, ok := documentkit.Of(s.Server).DocumentOwnerForHandler(w, r, core.RefusesDeleted)
	if !ok {
		return
	}
	conversationkit.Of(s.Server).CreateCommentFor(w, r, owner)
}

func (s *Server) listArtifactEvents(w http.ResponseWriter, r *http.Request) {
	who, ok := s.ActingReader(w, r)
	if !ok {
		return
	}
	owner, ok := documentkit.Of(s.Server).DocumentOwnerForHandler(w, r, core.ReadsDeleted)
	if !ok {
		return
	}
	options, err := core.ParseEventListOptions(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	events, err := s.ReadEvents(r.Context(), who, owner, options)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := core.EventPageAtTheCut(r.Context(), events); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	reader := s.ReadDisplayTrees(r.Context(), texttrees.Wanted(r))
	core.AttachEventTrees(events, reader)
	reader.Resolve()
	if _, limited := core.RestrictedPersonViewer(r.Context()); limited {
		w.Header().Set("Cache-Control", "private, no-store")
	}
	core.WriteJSON(w, http.StatusOK, core.ScopedEvents(events))
}
