package core

import (
	"github.com/sjawhar/envoy/internal/ciphertoken"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const ExclusionRosterPath = "key"

// ReadsExclusionRoster reports whether caller is reader, the service that DISPATCH_EXCLUSION_ROSTER_READERS
// names for a project, on a read-only credential of its own.
func ReadsExclusionRoster(caller model.Actor, reader string) bool {
	credential := caller.Credential
	return reader != "" && caller.Owner == nil && caller.Service != nil && *caller.Service == reader &&
		credential != nil && !credential.ServiceAccount && credential.ReadOnly &&
		credential.ProjectScope == ciphertoken.ProjectScopeNone && credential.Session == reader
}
