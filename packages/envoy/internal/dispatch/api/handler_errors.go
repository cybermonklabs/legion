package api

import (
	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/checks"
	apiissues "github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
)

func init() {
	apirefusal.Forwards(
		(*apiaccess.Server).WriteBrokerLookupError,
		(*server).writeV2DecodeError,
		(*apiissues.Server).WriteStatusChangeRefusal,
		(*apiissues.Server).RefuseStatusChangeKey,
		apiissues.RefuseStatusChangeKeyOf,
		(*apiissues.Server).RefusePriorityWrite,
		(*checks.Server).GithubReadRefusal,
		(*checks.Server).GithubUnanswered,
		(*checks.Server).JobRefusal,
		(*checks.Server).LogGitHubRead,
		(*checks.Server).CheckSourceAccess,
		(*checks.Server).SourceAccessError,
		(*checks.Server).LogSourceAccess,
	)
}
