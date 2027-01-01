package documents

import (
	"net/http"

	"github.com/jackc/pgx/v5"

	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	apiasks "github.com/sjawhar/envoy/internal/dispatch/api/asks"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"

	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (s *Server) listDocumentAsks(w http.ResponseWriter, r *http.Request) {
	if owner, ok := s.listedAskOwner(w, r); ok {
		apiasks.Of(s.Server).AskRoutes().ListOfOwner(w, r, owner)
	}
}

func (s *Server) listDocumentAsksV2(w http.ResponseWriter, r *http.Request) {
	if owner, ok := s.listedAskOwner(w, r); ok {
		apiasks.Of(s.Server).AskRoutes().ListOfOwnerV2(w, r, owner, core.V2Query[askroutes.IssueAsksV2Query](r))
	}
}

func (s *Server) listedAskOwner(w http.ResponseWriter, r *http.Request) (askroutes.Owner, bool) {
	if _, _, ok := s.AdmittedCaller(w, r); !ok {
		return askroutes.Owner{}, false
	}
	id, err := core.ParseArtifactID(r.PathValue("id"))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return askroutes.Owner{}, false
	}
	owner := conversationkit.Of(s.Server).AskOwner(core.DocumentOwner(id))
	owner.Held = func(b *pgx.Batch, seen func(model.Viewer)) error {
		if _, err := QueueDocumentAskOwner(b, r); err != nil {
			return err
		}
		return apiaccess.QueueSeen(r.Context(), b, core.ProjectPathArtifactForAPI, r, core.ArtifactNotFound(), seen)
	}
	return owner, true
}
