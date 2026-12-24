package api

import (
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

type newIssueSettings struct {
	Label   string `json:"label"`
	Session string `json:"session"`
}

func newIssueSettingsFrom(label, session string) (newIssueSettings, string) {
	set := newIssueSettings{Label: strings.TrimSpace(label), Session: strings.TrimSpace(session)}
	if text.Units16(set.Label) > contracts.IssueLabelMax {
		return set, "label"
	}
	if set.Session != "" {
		if _, err := model.ParseRoute("session:" + set.Session); err != nil {
			return set, "session"
		}
	}
	return set, ""
}

func (s *server) configuredNewIssue() newIssueSettings {
	if set, overridden := s.newIssueOverride(); overridden {
		return set
	}
	return newIssueSettings{Label: s.deps.NewIssueLabel, Session: s.deps.NewIssueSession}
}

func (s *server) getNewIssueSettings(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	WriteJSON(w, http.StatusOK, s.configuredNewIssue())
}
