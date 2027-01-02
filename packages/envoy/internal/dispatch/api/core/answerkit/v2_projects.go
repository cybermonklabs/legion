package answerkit

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var (
	RepositoryPathInvalidRefusal = apicode.Refusal{Condition: apicode.RepositoryPathInvalid, Code: apicode.InvalidRepository}
	GitHubAppKeyMissingRefusal   = apicode.Refusal{Condition: apicode.GitHubAppKeyMissing, Code: apicode.GitHubAppUnconfigured}
)

var (
	SourceInputRefusal = apicode.Refusal{Condition: apicode.SourceInputInvalid, Code: apicode.SourceInput}

	ProjectInputRefusal = apicode.Refusal{Condition: apicode.ProjectInputInvalid, Code: apicode.InvalidProject}
)
