package sightkit

import (
	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var ServiceCallerRefusal = apicode.Refusal{Condition: apicode.CallerProvesNoService, Code: apicode.ServiceCallerRequired}

func ProvesServiceAlone(caller model.Actor) bool {
	if caller.Service == nil || *caller.Service == "" || caller.Owner != nil || caller.Credential == nil || caller.Credential.ServiceAccount {
		return false
	}
	return caller.Credential.ProjectScope == cipheroauth.ProjectScopeNamed && !TieOf(caller).Tied()
}
