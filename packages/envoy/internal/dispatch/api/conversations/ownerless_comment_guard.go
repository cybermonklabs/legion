package conversations

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

const laterPostDescription = "A session that takes or answers a direct post which a later server wrote gets 503 RECOVERY_UNREADABLE and the connection closes: send the request again."

func (s *Server) actsAsSession(r *http.Request, supplied *model.Actor) bool {
	caller, human, ok := core.AdmittedCallerOf(r)
	if !ok || human {
		return false
	}
	_, noted, err := s.ResolveBearerSession(r, caller, supplied)
	if err != nil {
		return false
	}
	core.NoteActorSession(r, noted, supplied)
	return true
}

func (s *Server) RefuseMissingMessage(w http.ResponseWriter, r *http.Request, q core.Queryer, missing error) {
	refusal, err := core.MissingMessageRefusal(r.Context(), q, r.PathValue("id"), missing)
	if err == nil {
		err = refusal
	}
	s.WriteMissingMessage(w, r, err)
}
