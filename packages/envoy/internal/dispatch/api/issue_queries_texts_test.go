package api

// The listing's own order's eight texts of the present by name, its four walking and its four
// stored ones, and the eight together (listingTextsV1), which the plan, equality, timing and speed
// tests read; listIssues picks its text from issueListTextsBySort.
var (
	listingTextsV1                  = issueListTextsBySort[issueSortListing].listingTexts
	listIssuesQuery                 = listingTextsV1.unpaged
	listPinnedIssuesQuery           = listingTextsV1.pinned
	listIssuesPageQuery             = listingTextsV1.paged
	listPinnedIssuesPageQuery       = listingTextsV1.pinnedPaged
	listIssuesStoredQuery           = listingTextsV1.unpagedStored
	listPinnedIssuesStoredQuery     = listingTextsV1.pinnedStored
	listIssuesPageStoredQuery       = listingTextsV1.pagedStored
	listPinnedIssuesPageStoredQuery = listingTextsV1.pinnedPagedStored
)
