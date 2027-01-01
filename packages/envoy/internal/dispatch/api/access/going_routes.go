package access

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

type TextModelSetting struct {
	ModelConfigured bool `json:"model_configured"`
}

func (s *Server) TextModel() TextModelSetting {
	return TextModelSetting{ModelConfigured: s.Deps.Answerer != nil}
}

func (s *Server) getTextModelSetting(w http.ResponseWriter, _ *http.Request) {
	core.WriteJSON(w, http.StatusOK, s.TextModel())
}
