package api

import "net/http"

// The routes below served only the runtime that ran each issue's agents in one pod. Each answers every
// request 410 ROUTE_REMOVED, as the other removed routes do. The request and answer types stay, since
// the contract entries that added them still name them.

const (
	issuePodDeletePath          = "/legion/v1/issues/pod-delete"
	AnswerPodDelete    AnswerID = "pod-delete"
)

// PodUpdateRequest was the body of POST /legion/v1/issues/pod-update.
type PodUpdateRequest struct {
	GrantID string `json:"grantId"`
	Issue   string `json:"issue"`
}

// PodUpdateResponse was the answer of POST /legion/v1/issues/pod-update.
type PodUpdateResponse struct {
	Round   string `json:"round"`
	Reasons string `json:"reasons"`
	Opened  bool   `json:"opened"`
}

// PodDeleteRequest was the body of POST /legion/v1/issues/pod-delete.
type PodDeleteRequest struct {
	GrantID string `json:"grantId"`
	Issue   string `json:"issue"`
	Reason  string `json:"reason"`
}

// PodDeleteResponse was the answer of POST /legion/v1/issues/pod-delete.
type PodDeleteResponse struct {
	Pod       string `json:"pod"`
	TriesGoOn bool   `json:"triesGoOn"`
	Paused    bool   `json:"paused"`
}

const podRouteRemoved = "This route is removed: each agent runs in its own actor, so no pod holds an issue's agents to update, replace or delete. " +
	"To start an agent again, use retry; to start it in a new session, use fresh_session."

func (s *server) removedPodRoute(w http.ResponseWriter, r *http.Request) {
	s.writeFailure(w, r, http.StatusGone, "ROUTE_REMOVED", podRouteRemoved)
}

func (s *server) removedProjectMoveRoute(w http.ResponseWriter, r *http.Request) {
	s.writeFailure(w, r, http.StatusGone, "ROUTE_REMOVED",
		"This route (GET /legion/v1/operator/project/move) is removed: every project runs on actors, so no project moves.")
}
