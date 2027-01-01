package documents

import (
	"net/http"

	"github.com/jackc/pgx/v5"

	apiasks "github.com/sjawhar/envoy/internal/dispatch/api/asks"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"

	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
)

func (s *Server) listDocumentAsks(w http.ResponseWriter, r *http.Request) {
	if _, _, ok := s.AdmittedCaller(w, r); !ok {
		return
	}
	first := &pgx.Batch{}
	id, err := QueueDocumentAskOwner(first, r)
	if err == nil {
		err = s.Deps.Store.Pool.SendBatchInOneTrip(r.Context(), first).Close()
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	apiasks.Of(s.Server).AskRoutes().ListOfOwner(w, r, conversationkit.Of(s.Server).AskOwner(core.DocumentOwner(id)))
}

func (s *Server) listDocumentAsksV2(w http.ResponseWriter, r *http.Request) {
	if _, _, ok := s.AdmittedCaller(w, r); !ok {
		return
	}
	id, err := core.ParseArtifactID(r.PathValue("id"))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	held := func(b *pgx.Batch) error {
		_, err := QueueDocumentAskOwner(b, r)
		return err
	}
	apiasks.Of(s.Server).AskRoutes().ListOfDocumentV2(w, r, id, held, core.V2Query[askroutes.AskPageV2Query](r))
}
