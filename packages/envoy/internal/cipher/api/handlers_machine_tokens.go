package api

import (
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

// machineTokensResponse gives Dispatch the count and the latest expiry for one project.
// It reports aggregate data without identifying any token, person or session.
type machineTokensResponse struct {
	// Project is the key the request named.
	Project string `json:"project"`
	// LiveTokens is the number of live developer-box tokens that list Project.
	LiveTokens int `json:"live_tokens"`
	// LastExpiresAt is the latest expiry in UTC, or null when LiveTokens is zero.
	LastExpiresAt *time.Time `json:"last_expires_at"`
}

// countMachineTokens answers Dispatch's query before a switch to private. It reads only the
// broker's token store. A project with no live developer-box tokens has a count of zero.
func (s *server) countMachineTokens(w http.ResponseWriter, r *http.Request, _ string) {
	query := r.URL.Query()
	projects, err := oauthwire.ParseProjects(query.Get("project"))
	if err != nil || len(projects) != 1 || len(query["project"]) != 1 {
		writeError(w, http.StatusBadRequest, "PROJECT_INPUT", "Set project to one project key, for example PRIV.")
		return
	}
	project := projects[0]
	live, err := s.deps.Enroll.Store.LiveDeveloperBoxTokens(r.Context(), project)
	if err != nil {
		writeUnavailable(w, "DATABASE_UNAVAILABLE", "count the live developer-box tokens", err)
		return
	}
	answer := machineTokensResponse{Project: project, LiveTokens: live.Live}
	if !live.LastExpiresAt.IsZero() {
		last := live.LastExpiresAt.UTC()
		answer.LastExpiresAt = &last
	}
	writeJSON(w, http.StatusOK, answer)
}
