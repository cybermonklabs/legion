package api

import "github.com/sjawhar/envoy/internal/dispatch/apirefusal"

func init() {
	apirefusal.Forwards(
		(*server).writeBrokerLookupError,
		(*server).writeV2DecodeError,
		(*server).writeStatusChangeRefusal,
		(*server).refuseStatusChangeKey,
		refuseStatusChangeKeyOf,
		(*server).refusePriorityWrite,
		(*server).githubReadRefusal,
		(*server).githubUnanswered,
		(*server).jobRefusal,
		(*server).logGitHubRead,
		(*server).checkSourceAccess,
		(*server).sourceAccessError,
		(*server).logSourceAccess,
	)
}
