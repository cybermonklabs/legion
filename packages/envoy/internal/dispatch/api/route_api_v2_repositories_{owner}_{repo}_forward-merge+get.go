package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/repositories/{owner}/{repo}/forward-merge", Auth: authAny, Versions: onlyV2,
		Read: readNoHistoryNoted("The App reads GitHub and records its rate-limit observations, as the app-installation read does; the conflict worker writes no Dispatch data."),
		Description: "Read one approved from commit and new to commit against base, a branch resolved once through Dispatch's contents-read App token. " +
			"The merge window's conflict worker answers forward_merge_only and the complete conflict_merges inventory. " +
			"read=false with reason means access, resolution or worker failure, including an older worker with no inventory; a valid false verdict is read=true. " +
			"The worker's clones are SHA-1 repositories, so from and to of a SHA-256 repository, 64 hex digits, are 400 INVALID_QUERY before any read. " +
			"This read retries nothing and changes no approval or workflow state.",
		Handler:  s.getForwardMerges,
		Resource: "forward-merge", Kind: kindSingleton,
		Query: forwardMergesQuery{},
		Shape: routeShape{Status: http.StatusOK, Response: forwardMergesResponse{}},
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, repositoryPathInvalidRefusal,
			{Condition: apicode.ForwardMergeQueryInvalid, Code: apicode.InvalidQuery}},
	}
})
