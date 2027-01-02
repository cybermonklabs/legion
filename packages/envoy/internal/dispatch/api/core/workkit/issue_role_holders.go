package workkit

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core/callerkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/sightkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/wirekit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func LegionDaemonSessionOf(key string) string {
	return sightkit.LegionDaemonSessionPrefix + wirekit.LegionProjectOf(key)
}

func OwnDaemonCaller(caller model.Actor, daemon string) bool {
	switch {
	case caller.Credential.Holds(model.ScopePerson):
		return false
	case callerkit.CredentialProvesSession(caller):
		return caller.ID == daemon && caller.Credential.Holds(model.ScopeLegionStatus)
	}
	return caller.Owner == nil
}
