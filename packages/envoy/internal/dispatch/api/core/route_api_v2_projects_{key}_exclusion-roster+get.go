package core

import (
	"github.com/sjawhar/envoy/internal/ciphertoken"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const ExclusionRosterPath = "key"

func readsExclusionRoster(caller model.Actor, reader string) bool {
	credential := caller.Credential
	return reader != "" && caller.Owner == nil && caller.Service != nil && *caller.Service == reader &&
		credential != nil && !credential.ServiceAccount && credential.ReadOnly &&
		credential.ProjectScope == ciphertoken.ProjectScopeNone && credential.Session == reader
}
