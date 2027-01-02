package workkit

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core/callerkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func WorkflowPeopleSession(caller model.Actor) string {
	if caller.Credential != nil && !caller.Credential.Delegated && caller.Proven &&
		callerkit.CredentialProvesSession(caller) && caller.Credential.Session == caller.ID {
		return caller.ID
	}
	return ""
}
