package documents

import (
	"net/http"

	"github.com/jackc/pgx/v5"

	apiasks "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/asks"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/conversationkit"

	askroutes "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks/routes"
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
	owner := conversationkit.Of(s.Server).AskOwner(core.DocumentOwner(id))
	owner.Held = func(b *pgx.Batch) error {
		_, err := QueueDocumentAskOwner(b, r)
		return err
	}
	apiasks.Of(s.Server).AskRoutes().ListOfOwnerV2(w, r, owner, core.V2Query[askroutes.IssueAsksV2Query](r))
}
