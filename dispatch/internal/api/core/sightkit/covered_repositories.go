package sightkit

import (
	"github.com/cybermonklabs/legion/dispatch/internal/api/apicode"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/packages/envoy/cipheroauth"
)

var ServiceCallerRefusal = apicode.Refusal{Condition: apicode.CallerProvesNoService, Code: apicode.ServiceCallerRequired}

func ProvesServiceAlone(caller model.Actor) bool {
	if caller.Service == nil || *caller.Service == "" || caller.Owner != nil || caller.Credential == nil {
		return false
	}
	if caller.Credential.ServiceAccount {
		return true
	}
	return caller.Credential.ProjectScope == cipheroauth.ProjectScopeNamed && !TieOf(caller).Tied()
}
