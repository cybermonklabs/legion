package access

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

type textModelSetting struct {
	ModelConfigured bool `json:"model_configured"`
}

func (s *Server) getTextModelSetting(w http.ResponseWriter, _ *http.Request) {
	core.WriteJSON(w, http.StatusOK, textModelSetting{ModelConfigured: s.Deps.Answerer != nil})
}
