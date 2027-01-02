//go:build testhooks

package issues

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func (s *Server) aroundNewIssueSettings(read func(*http.Request) (core.NewIssueSettings, error)) func(*http.Request) (core.NewIssueSettings, error) {
	set := s.Hooks.NewIssueOverride.Load()
	if set == nil {
		return read
	}
	return func(*http.Request) (core.NewIssueSettings, error) { return *set, nil }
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
	set, _, err := NewIssueSettingsFrom(input.Label, input.Session)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.Hooks.NewIssueOverride.Store(&set)
	routing.WriteJSON(w, http.StatusOK, set)
}
