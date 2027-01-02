package core

import (
	"net/http"

	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (s *Server) isIssueDaemon(r *http.Request, actor model.Actor, key string) bool {
	if actor.Kind != "session" {
		return false
	}
	if actor.ID == LegionDaemonSessionOf(key) {
		caller, _, ok := AdmittedCallerOf(r)
		return ok && OwnDaemonCaller(caller, actor.ID)
	}
	project, daemon := strings.CutPrefix(actor.ID, LegionDaemonSessionPrefix)
	if !daemon {
		return false
	}
	session, proved, err := s.CallerSession(r)
	if err != nil {
		return false
	}
	named, err := s.CallerProject(r)
	return err == nil && proved && session == actor.ID && named.Tied() && named.Is(project) && s.CallerHoldsScope(r, model.ScopeLegionStatus)
}
