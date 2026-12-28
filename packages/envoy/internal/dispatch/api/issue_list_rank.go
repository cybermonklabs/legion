package api

import (
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/issuelist"
)

const (
	rankArmAllV1 = `($1::text = '')`
	rankArmOne   = `(i.project_key = $1::text)`
)

var (
	rankListingsV1, rankListingsV1Limited               = rankListingTextsOf(rankArmAllV1, false), rankListingTextsOf(rankArmAllV1, true)
	rankProjectListingsV1, rankProjectListingsV1Limited = rankListingTextsOf(rankArmOne, false), rankListingTextsOf(rankArmOne, true)
)

func rankListingTextsOf(arm string, limited bool) listingTexts {
	return listingTextsOf(arm, issuelist.Terms(issuelist.Keys{Sort: issuelist.SortRank}), func(filters string) string {
		return "where " + arm + " and exists (select 1 " + strings.Replace(filters, "where "+arm, "where true", 1) + " offset 0)"
	}, limited)
}
