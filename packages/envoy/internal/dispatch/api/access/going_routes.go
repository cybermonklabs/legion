package access

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

type textModelSetting struct {
	ModelConfigured bool `json:"model_configured"`
}

func (s *Server) getTextModelSetting(w http.ResponseWriter, _ *http.Request) {
	routing.WriteJSON(w, http.StatusOK, textModelSetting{ModelConfigured: s.Deps.Answerer != nil})
}
