package documents

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

type artifactEventsV2Query struct {
	core.AsOfQuery          `dispatch:"private"`
	core.OwnerEventsV2Query `dispatch:"private"`
}

func (s *Server) listArtifactEventsV2(w http.ResponseWriter, r *http.Request) {
	artifact, owner, err := s.DocumentOwnerFromRequest(r.Context(), s.Deps.Store.Pool, r, core.ReadsDeleted)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	var lastSeq int64
	if err := s.Deps.Store.Pool.QueryRow(r.Context(), `select last_seq from artifacts where id = $1`, artifact.ID).Scan(&lastSeq); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			s.WriteHandlerError(w, r, core.Errorf(apicode.ArtifactNotFound, "no document %s", artifact.ID))
			return
		}
		s.WriteHandlerError(w, r, fmt.Errorf("read the document's event sequence: %w", err))
		return
	}
	read, err := core.OwnerEventsReadOf(r, core.V2Query[artifactEventsV2Query](r).OwnerEventsV2Query, lastSeq)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	events, err := s.ReadOwnerEventsV2(r.Context(), s.RequestReader(r), owner, read)
	if err == nil {
		err = core.EventPageAtTheCut(r.Context(), events.Items, "/items")
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	reader := s.ReadDisplayTrees(r.Context(), texttrees.Wanted(r))
	core.AttachEventTrees(events.Items, reader)
	reader.Resolve()
	if _, limited := core.RestrictedPersonViewer(r.Context()); limited {
		w.Header().Set("Cache-Control", "private, no-store")
	}
	core.WriteJSON(w, http.StatusOK, core.ScopedEventPage(events))
}
