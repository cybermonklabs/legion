package api

import (
	"context"
	"net/http"
)

const ActorStoreCheckPath = "/legion/v1/actors/store-check"
const ActorRebindPath = "/legion/v1/actors/rebind"

type ActorDiagnostics interface {
	ActorDiagnosticsEnabled() bool
	ActorStoreCheck(ctx context.Context, issue, role string, launcher bool, args []string) error
	ActorRebind(ctx context.Context, issue, role string) error
}

type ActorDiagnosticRequest struct {
	Issue     string   `json:"issue"`
	Role      string   `json:"role,omitempty"`
	Launcher  bool     `json:"launcher,omitempty"`
	Arguments []string `json:"arguments,omitempty"`
}

func (s *server) actorDiagnostic(w http.ResponseWriter, r *http.Request, rebind bool) {
	if r.TLS == nil || s.actorDiagnostics == nil || !s.actorDiagnostics.ActorDiagnosticsEnabled() {
		s.refuse(w, r, http.StatusForbidden, "actor store diagnostics are not enabled on this daemon")
		return
	}
	var req ActorDiagnosticRequest
	if !s.readBody(w, r, &req, nil) {
		return
	}
	var err error
	if rebind {
		if req.Launcher || len(req.Arguments) != 0 {
			s.refuse(w, r, http.StatusBadRequest, "actor rebind needs only an issue and role")
			return
		}
		err = s.actorDiagnostics.ActorRebind(r.Context(), req.Issue, req.Role)
	} else {
		err = s.actorDiagnostics.ActorStoreCheck(r.Context(), req.Issue, req.Role, req.Launcher, req.Arguments)
	}
	if err != nil {
		s.logRequestFailure(r, err, "api: actor store diagnostic failed")
		s.refuse(w, r, http.StatusConflict, "actor store diagnostic failed; see the daemon log")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
