package checks

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/apirefusal"
)

func init() {
	apirefusal.Forwards(
		(*Server).GithubReadRefusal,
		(*Server).GithubUnanswered,
		(*Server).JobRefusal,
		(*Server).LogGitHubRead,
		(*Server).CheckSourceAccess,
		(*Server).SourceAccessError,
		(*Server).LogSourceAccess,
	)
}
