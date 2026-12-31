package issues

import (
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/issuelist"
)

var (
	rankListingsV1         = rankListingTextsOf(`($1::text = '')`)
	rankProjectListingsV1  = rankListingTextsOf(`(i.project_key = $1::text)`)
	rankProjectsListingsV1 = rankListingTextsOf(core.IssueListProjectsFilter)
)

func rankListingTextsOf(arm string) listingTexts {
	return listingTextsOf(arm, issuelist.Terms(issuelist.Keys{Sort: issuelist.SortRank}), func(filters string) string {
		return "where " + arm + " and exists (select 1 " + strings.Replace(filters, "where "+arm, "where true", 1) + " offset 0)"
	})
}
