package api

import (
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

// countedOutside is the word the count answers under counted: what live_tokens counts, the live
// tokens that list the project outside its own identities (store.Store.LiveOutsideTokens). A
// Dispatch that reads an answer with no counted reads it as unanswered, so it never takes the
// developer-box count of a broker before this one for an outside count.
const countedOutside = "outside"

// machineTokensResponse gives Dispatch the count and the latest expiry for one project.
// It reports aggregate data without identifying any token, person or session.
type machineTokensResponse struct {
	// Project is the key the request named.
	Project string `json:"project"`
	// LiveTokens is the number of live tokens that list Project and whose identity is not one of
	// the project's own.
	LiveTokens int `json:"live_tokens"`
	// LastExpiresAt is the latest expiry in UTC, or null when LiveTokens is zero.
	LastExpiresAt *time.Time `json:"last_expires_at"`
	// Counted is countedOutside, what LiveTokens counts.
	Counted string `json:"counted"`
	// DaemonListed is whether an account entry fixes the session legion-daemon:<Project>, the
	// project's Legion daemon, whose confirmation the switch then needs (oauth.Provider.DaemonListed).
	DaemonListed bool `json:"daemon_listed"`
}

// countOutsideTokens answers Dispatch's query before a switch to private. It reads only the
// broker's token store and its own listed identities. A project with no live outside tokens has a
// count of zero.
func (s *server) countOutsideTokens(w http.ResponseWriter, r *http.Request, _ string) {
	query := r.URL.Query()
	projects, err := oauthwire.ParseProjects(query.Get("project"))
	if err != nil || len(projects) != 1 || len(query["project"]) != 1 {
		writeError(w, http.StatusBadRequest, "PROJECT_INPUT", "Set project to one project key, for example PRIV.")
		return
	}
	project := projects[0]
	live, err := s.deps.Enroll.Store.LiveOutsideTokens(r.Context(), project)
	if err != nil {
		writeUnavailable(w, "DATABASE_UNAVAILABLE", "count the live outside tokens", err)
		return
	}
	answer := machineTokensResponse{Project: project, LiveTokens: live.Live, Counted: countedOutside, DaemonListed: s.deps.OAuth.DaemonListed(project)}
	if live.LastExpiresAt != nil {
		last := live.LastExpiresAt.UTC()
		answer.LastExpiresAt = &last
	}
	writeJSON(w, http.StatusOK, answer)
}
