package core

import (
	"github.com/cybermonklabs/legion/dispatch/internal/model"
)

func WorkflowPeopleSession(caller model.Actor) string {
	if caller.Credential != nil && !caller.Credential.Delegated && caller.Proven &&
		CredentialProvesSession(caller) && caller.Credential.Session == caller.ID {
		return caller.ID
	}
	return ""
}
