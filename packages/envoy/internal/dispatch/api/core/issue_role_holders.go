package core

import (
	"net/http"

	"strings"

	"github.com/sjawhar/envoy/cipheroauth"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func LegionProjectOf(key string) string {
	project, _, _ := strings.Cut(key, "-")
	return project
}

const LegionDaemonSessionPrefix = cipheroauth.LegionDaemonSessionPrefix

func LegionDaemonSessionOf(key string) string {
	return LegionDaemonSessionPrefix + LegionProjectOf(key)
}

func (s *Server) isIssueDaemon(r *http.Request, actor model.Actor, key string) (bool, error) {
	if actor.Kind != "session" {
		return false, nil
	}
	if actor.ID == LegionDaemonSessionOf(key) {
		caller, _, ok := AdmittedCallerOf(r)
		return ok && OwnDaemonCaller(caller, actor.ID), nil
	}
	project, daemon := strings.CutPrefix(actor.ID, LegionDaemonSessionPrefix)
	if !daemon {
		return false, nil
	}
	session, proved, err := s.CallerSession(r)
	if err != nil {
		return false, err
	}
	named, err := s.CallerProject(r)
	if err != nil {
		return false, err
	}
	return proved && session == actor.ID && named.Tied() && named.Is(project) && s.CallerHoldsScope(r, model.ScopeLegionStatus), nil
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
