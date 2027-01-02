// Package github declares github's operations. It imports no handler, so the published document and
// a Go client read the operations without the server.
package github

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// Operations is github's set.
var Operations = routing.NewSet("github", routing.Policy{})

// Repository is the repository that an operation's path names.
type Repository struct {
	Owner string `path:"owner"`
	Repo  string `path:"repo"`
}

var (
	undeclaredKeyRefusal           = apicode.Refusal{Condition: apicode.QueryKeyUndeclared, Code: apicode.QueryKeyUnknown}
	browserPrincipalMissingRefusal = apicode.Refusal{Condition: apicode.BrowserPrincipalMissing, Code: apicode.BrowserSignInRequired}
	repositoryPathInvalidRefusal   = apicode.Refusal{Condition: apicode.RepositoryPathInvalid, Code: apicode.InvalidRepository}
	gitHubAppKeyMissingRefusal     = apicode.Refusal{Condition: apicode.GitHubAppKeyMissing, Code: apicode.GitHubAppUnconfigured}
	gitHubReadFailedRefusal        = apicode.Refusal{Condition: apicode.GitHubReadFailed, Code: apicode.GitHubUnreadable}

	readNoHistory = routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory}
)
