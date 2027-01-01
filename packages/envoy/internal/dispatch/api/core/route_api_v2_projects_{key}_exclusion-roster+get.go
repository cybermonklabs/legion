package core

import (
	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var ServiceCallerRefusal = apicode.Refusal{Condition: apicode.CallerProvesNoService, Code: apicode.ServiceCallerRequired}

// ExclusionRosterPattern is the one route that a project's exclusion roster service reads, and
// ExclusionRosterPath the value of it that names the project.
const (
	ExclusionRosterPattern = "/projects/{key}/exclusion-roster"
	ExclusionRosterPath    = "key"
)

// ReadsExclusionRoster reports whether caller is the service that DISPATCH_EXCLUSION_ROSTER_READERS names
// for project, on a read-only credential of its own.
func (s *Server) ReadsExclusionRoster(caller model.Actor, project string) bool {
	reader, credential := s.Deps.ExclusionRosterReaders[project], caller.Credential
	return reader != "" && caller.Owner == nil && caller.Service != nil && *caller.Service == reader &&
		credential != nil && !credential.ServiceAccount && credential.ReadOnly &&
		credential.ProjectScope == cipheroauth.ProjectScopeNone && credential.Session == reader
}
