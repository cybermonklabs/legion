package api

import (
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

// closingFenceRequest is Dispatch's body of POST /v1/admin/closing-fences: the project and the
// start of its closing state, as Dispatch's projects row names it (closing_since).
type closingFenceRequest struct {
	// Project is the one project key whose closing state Dispatch is fencing.
	Project string `json:"project"`
	// ClosingSince is the database timestamp that names that closing state.
	ClosingSince *time.Time `json:"closing_since"`
}

// closingFenceResponse is the fence the broker wrote, or found written: the project, the closing
// state's start, when the broker wrote the fence on its database's clock, and whether the
// broker's listed identities hold the project's Legion daemon (oauth.Provider.DaemonListed).
type closingFenceResponse struct {
	// Project is the project whose closing state was fenced.
	Project string `json:"project"`
	// ClosingSince is the closing state's database timestamp.
	ClosingSince time.Time `json:"closing_since"`
	// FencedAt is when the broker's database wrote the fence.
	FencedAt time.Time `json:"fenced_at"`
	// DaemonListed reports whether the broker lists the project's daemon identity.
	DaemonListed bool `json:"daemon_listed"`
}

// fenceClosingProject writes the broker's fence of one closing state of a project
// (store.Store.FenceClosing) for Dispatch, which asks for it before it completes a switch to
// private, and answers it once it has committed. The fence waits for every mint that holds the
// project's shared count lock, and from then on every mint of an identity outside the project
// refuses a token that lists it on an answer asked before the fence (oauthstore.Store.FencedAfter).
// A second call for the same project and closing state answers the row it finds.
//
// A broker that reads no project's state (oauth.Provider.ReadsProjectState, BROKER_PROJECT_ACCESS_URL
// unset) knows no closing project, so it cannot hold an outside mint for one: it answers 409
// PROJECT_STATE_UNREAD, naming the setting, and writes no fence.
func (s *server) fenceClosingProject(w http.ResponseWriter, r *http.Request, _ string) {
	var body closingFenceRequest
	if !readJSON(w, r, &body, "CLOSING_FENCE_INPUT") {
		return
	}
	projects, err := oauthwire.ParseProjects(body.Project)
	if err != nil || len(projects) != 1 || body.ClosingSince == nil || body.ClosingSince.IsZero() {
		writeError(w, http.StatusBadRequest, "CLOSING_FENCE_INPUT", "Send project, one project key such as PRIV, and closing_since, the RFC 3339 time its closing state began.")
		return
	}
	if !s.deps.OAuth.ReadsProjectState() {
		writeError(w, http.StatusConflict, "PROJECT_STATE_UNREAD", "This broker reads no project's state (BROKER_PROJECT_ACCESS_URL is unset), so it knows no closing project and holds no token's mint for one: it wrote no fence. Its operator sets BROKER_PROJECT_ACCESS_URL and BROKER_PROJECT_ACCESS_TOKEN_FILE.")
		return
	}
	project := projects[0]
	fence, err := s.deps.Enroll.Store.FenceClosing(r.Context(), project, *body.ClosingSince)
	if err != nil {
		writeUnavailable(w, "DATABASE_UNAVAILABLE", "write the closing fence", err)
		return
	}
	writeJSON(w, http.StatusOK, closingFenceResponse{
		Project: fence.Project, ClosingSince: fence.ClosingSince.UTC(), FencedAt: fence.FencedAt.UTC(),
		DaemonListed: s.deps.OAuth.DaemonListed(project),
	})
}
