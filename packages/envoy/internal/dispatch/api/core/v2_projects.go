package core

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var (
	RepositoryPathInvalidRefusal = apicode.Refusal{Condition: apicode.RepositoryPathInvalid, Code: apicode.InvalidRepository}
	GitHubAppKeyMissingRefusal   = apicode.Refusal{Condition: apicode.GitHubAppKeyMissing, Code: apicode.GitHubAppUnconfigured}
)
