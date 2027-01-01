package core

import (
	"net/http"

	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/cipheroauth"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func LegionProjectOf(key string) string {
	project, _, _ := strings.Cut(key, "-")
	return project
}

const LegionDaemonSessionPrefix = cipheroauth.LegionDaemonSessionPrefix

func LegionDaemonSessionOf(key string) string {
	return LegionDaemonSessionPrefix + LegionProjectOf(key)
}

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

func OwnDaemonCaller(caller model.Actor, daemon string) bool {
	switch {
	case caller.Credential.Holds(model.ScopePerson):
		return false
	case CredentialProvesSession(caller):
		return caller.ID == daemon && caller.Credential.Holds(model.ScopeLegionStatus)
	}
	return caller.Owner == nil
}
