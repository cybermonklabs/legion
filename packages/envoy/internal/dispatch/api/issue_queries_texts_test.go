package api

// The listing's own order's twelve texts of the present (listingTextsV1), its four walking, four
// stored and four resolved ones, which the plan, equality, timing and speed tests read, and its
// four walking texts by name; listIssues picks its text from issueListTextsBySort.
var (
	listingTextsV1            = issueListTextsBySort[issueSortListing].listingTexts
	listIssuesQuery           = listingTextsV1.walk.unpaged
	listPinnedIssuesQuery     = listingTextsV1.walk.pinned
	listIssuesPageQuery       = listingTextsV1.walk.paged
	listPinnedIssuesPageQuery = listingTextsV1.walk.pinnedPaged
)
