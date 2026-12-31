//go:build testhooks

package issues

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func (s *Server) newIssueOverride() (core.NewIssueSettings, bool) {
	if set := s.Hooks.NewIssueOverride.Load(); set != nil {
		return *set, true
	}
	return core.NewIssueSettings{}, false
}

type newIssueSettingsInput struct {
	Label   string `json:"label" required:"true"`
	Session string `json:"session" required:"true"`
}

func (s *Server) setNewIssueSettings(w http.ResponseWriter, r *http.Request) {
	var input newIssueSettingsInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	set, problem := NewIssueSettingsFrom(input.Label, input.Session)
	switch problem {
	case "label":
		core.WriteError(w, r, apicode.InvalidBody,
			"label must be a label an issue may carry, or empty for none")
		return
	case "session":
		core.WriteError(w, r, apicode.InvalidBody,
			"session must be a session id, or empty for no conversation")
		return
	}
	s.Hooks.NewIssueOverride.Store(&set)
	routing.WriteJSON(w, http.StatusOK, set)
}
