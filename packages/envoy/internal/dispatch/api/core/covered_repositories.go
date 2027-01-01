package core

import (
	"github.com/cybermonklabs/legion/packages/envoy/cipheroauth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

var ServiceCallerRefusal = apicode.Refusal{Condition: apicode.CallerProvesNoService, Code: apicode.ServiceCallerRequired}

func provesServiceAlone(caller model.Actor) bool {
	if caller.Service == nil || *caller.Service == "" || caller.Owner != nil || caller.Credential == nil {
		return false
	}
	if caller.Credential.ServiceAccount {
		return true
	}
	return caller.Credential.ProjectScope == cipheroauth.ProjectScopeNamed && !TieOf(caller).Tied()
}
