package documents

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"

	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

type artifactEventsV2Query struct {
	core.AsOfQuery          `dispatch:"private"`
	core.OwnerEventsV2Query `dispatch:"private"`
}

func (s *Server) listArtifactEventsV2(w http.ResponseWriter, r *http.Request) {
	var events core.Page[model.Event]
	var err error
	if _, atCut := asof.CutFrom(r.Context()); atCut {
		err = asof.InSnapshot(r.Context(), s.Deps.Store.Pool, func(tx pgx.Tx) error {
			ctx, err := apiaccess.SeenDocumentV2(r.Context(), tx, r)
			if err != nil {
				return err
			}
			r = r.WithContext(ctx)
			owner, read, err := s.artifactEventsReadOf(r, tx)
			if err != nil {
				return err
			}
			if events, err = s.ReadOwnerEventsV2In(ctx, tx, s.RequestReader(r), owner, read); err != nil {
				return err
			}
			return core.EventPageAtTheCut(ctx, events.Items, "/items")
		})
	} else {
		var owner core.Owner
		var read core.OwnerEventsRead
		if owner, read, err = s.artifactEventsReadOf(r, s.Deps.Store.Pool); err == nil {
			events, err = s.ReadOwnerEventsV2(r.Context(), s.RequestReader(r), owner, read)
		}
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
	core.WriteTreesJSON(w, r, core.ScopedEventPage(events))
}

func (s *Server) artifactEventsReadOf(r *http.Request, q core.Queryer) (core.Owner, core.OwnerEventsRead, error) {
	artifact, owner, err := s.DocumentOwnerFromRequest(r.Context(), q, r, core.ReadsDeleted)
	if err != nil {
		return core.Owner{}, core.OwnerEventsRead{}, err
	}
	var last int64
	if err := q.QueryRow(r.Context(), `select last_seq from artifacts where id = $1`, artifact.ID).Scan(&last); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			err = core.Errorf(apicode.ArtifactNotFound, "no document %s", artifact.ID)
		} else {
			err = fmt.Errorf("read the document's event sequence: %w", err)
		}
		return core.Owner{}, core.OwnerEventsRead{}, err
	}
	read, err := core.OwnerEventsReadOf(r, core.V2Query[artifactEventsV2Query](r).OwnerEventsV2Query, last)
	return owner, read, err
}
