package issues

import (
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/issuelist"
)

var (
	rankListingsV1, rankListingsV1Limited                 = rankListingTextsOf(rankEveryProject, false), rankListingTextsOf(rankEveryProject, true)
	rankProjectListingsV1, rankProjectListingsV1Limited   = rankListingTextsOf(rankOneProject, false), rankListingTextsOf(rankOneProject, true)
	rankProjectsListingsV1, rankProjectsListingsV1Limited = rankListingTextsOf(core.IssueListProjectsFilter, false), rankListingTextsOf(core.IssueListProjectsFilter, true)
)

const (
	rankEveryProject = `($1::text = '')`
	rankOneProject   = `(i.project_key = $1::text)`
)

func rankListingTextsOf(arm string, limited bool) listingTexts {
	return listingTextsOf(arm, issuelist.Terms(issuelist.Keys{Sort: issuelist.SortRank}), func(filters string) string {
		return "where " + arm + " and exists (select 1 " + strings.Replace(filters, "where "+arm, "where true", 1) + " offset 0)"
	}, limited)
}
