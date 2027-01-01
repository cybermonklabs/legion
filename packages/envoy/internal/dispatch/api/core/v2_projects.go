package core

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"net/http"
)

var (
	RepositoryPathInvalidRefusal = apicode.Refusal{Condition: apicode.RepositoryPathInvalid, Code: apicode.InvalidRepository}
	GitHubAppKeyMissingRefusal   = apicode.Refusal{Condition: apicode.GitHubAppKeyMissing, Code: apicode.GitHubAppUnconfigured}
)

var (
	SourceInputRefusal = apicode.Refusal{Condition: apicode.SourceInputInvalid, Code: apicode.SourceInput}

	ProjectInputRefusal = apicode.Refusal{Condition: apicode.ProjectInputInvalid, Code: apicode.InvalidProject}
)

func (s *Server) RequireProjectV2(w http.ResponseWriter, r *http.Request, key string) bool {
	if _, err := s.LoadProject(r.Context(), s.Deps.Store.Pool, key); err != nil {
		s.WriteHandlerError(w, r, err)
		return false
	}
	return true
}
