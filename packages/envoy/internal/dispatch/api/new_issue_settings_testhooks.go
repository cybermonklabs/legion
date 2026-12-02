//go:build testhooks

package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// newIssueOverride is what the new-issue test hook last set (setNewIssueSettings), and whether it
// set anything. The production build's twin answers none.
func (s *server) newIssueOverride() (newIssueSettings, bool) {
	if set := s.hooks.newIssueOverride.Load(); set != nil {
		return *set, true
	}
	return newIssueSettings{}, false
}

// newIssueSettingsInput is the body of POST /api/v1/settings/new-issue/_test and of POST
// /api/v2/_test/settings/new-issue. It carries the same two fields the read answers and is a type
// of its own because the two directions cannot share one schema: a request body requires what its
// fields tag required, a response what Go always writes, and the emitter refuses a Go type
// reflected as both (routes_shapes.go, openapi.go). Both are required here, since the hook sets
// the pair and clearing one is sending it empty.
type newIssueSettingsInput struct {
	Label   string `json:"label" required:"true"`
	Session string `json:"session" required:"true"`
}

// setNewIssueSettings is POST /api/v1/settings/new-issue/_test and POST
// /api/v2/_test/settings/new-issue, {label, session}: from now on this process answers GET
// /api/v1/settings/new-issue and GET /api/v2/settings/new-issue with these two values in place of
// the ones its environment set, so a browser test can read the bar with a label and a session
// configured and then with the session cleared, which no deployment setting can change while the
// server runs. It acts on the process the call lands on, as the slow-write hook does. Test-only:
// mounted only under Deps.TestHooks.Enabled.
func (s *server) setNewIssueSettings(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	var input newIssueSettingsInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	set, problem := newIssueSettingsFrom(input.Label, input.Session)
	switch problem {
	case "label":
		writeError(w, r, apicode.InvalidBody,
			"label must be a label an issue may carry, or empty for none")
		return
	case "session":
		writeError(w, r, apicode.InvalidBody,
			"session must be a session id, or empty for no conversation")
		return
	}
	s.hooks.newIssueOverride.Store(&set)
	WriteJSON(w, http.StatusOK, set)
}
