package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
)

// ProjectMoveRoute reads the project's move off the Agent Sandbox runtime onto actors.
const ProjectMoveRoute = "/legion/v1/operator/project/move"

// ErrNoProjectMove is a daemon that reads no move: it runs neither the Agent Sandbox runtime nor an
// actor runtime with runtime.actors.move_from.
var ErrNoProjectMove = errors.New("this daemon reads no move: it runs neither the Agent Sandbox runtime nor the actor runtime with runtime.actors.move_from")

// ProjectMove reads the project's move: each old Sandbox's record and the Sandboxes the old cluster
// still lists.
type ProjectMove interface {
	ReadMove(ctx context.Context) (ProjectMoveResponse, error)
}

type ProjectMoveResponse struct {
	// Records are the move records of the project's old Sandboxes, in Sandbox name order.
	Records []ProjectMoveRecord `json:"records"`
	// Listed are the Sandboxes of the project that the old cluster still lists.
	Listed []ProjectMoveSandbox `json:"listed"`
	// Faults are the records that fail their check (a delete with no push, rescue or confirmed
	// conversation, a saved report left unanswered, a write after the fence) and the listed
	// Sandboxes that no record names.
	Faults []string `json:"faults"`
	// Depends says why the project still depends on the Agent Sandbox runtime: a listed Sandbox or
	// an unfinished move. It is empty once the project no longer depends on it.
	Depends []string `json:"depends"`
}

type ProjectMoveSandbox struct {
	Name  string `json:"name"`
	UID   string `json:"uid"`
	Kind  string `json:"kind"`
	Issue string `json:"issue,omitempty"`
}

type ProjectMoveRecord struct {
	ProjectMoveSandbox
	Phase string `json:"phase"`
	Held  string `json:"held,omitempty"`
	// Outcome is what the move did with an issue's work: pushed, rescued, nothing or no-disk.
	Outcome string `json:"outcome,omitempty"`
	// Session is the controller's conversation as the move found it in the session store.
	Session string `json:"session,omitempty"`
	// Record is the whole record, as package sandboxmove encodes it.
	Record json.RawMessage `json:"record"`
}

func (s *server) readProjectMove(w http.ResponseWriter, r *http.Request) {
	if s.projectMove == nil {
		s.refuse(w, r, http.StatusConflict, ErrNoProjectMove.Error())
		return
	}
	view, err := s.projectMove.ReadMove(r.Context())
	switch {
	case errors.Is(err, ErrNoProjectMove):
		s.refuse(w, r, http.StatusConflict, err.Error())
		return
	case err != nil:
		s.logRequestFailure(r, err, "api: the project's move could not be read")
		s.refuse(w, r, http.StatusInternalServerError, "read the project's move: "+err.Error())
		return
	}
	s.writeUnparsedAnswer(w, r, http.StatusOK, view)
}
