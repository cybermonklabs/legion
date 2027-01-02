//go:build testhooks

package lists

// What the tests of several subjects borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const IssueContinuationSweepLimitForTest = issueContinuationSweepLimit

var SweepIssueContinuationsForTest = SweepIssueContinuations

// What the tests of several subjects borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type IssueListPageV2ForTest = IssueListPageV2

func NewV2IssueListTextKeyForTest(f V2IssueListTextKeyFieldsForTest) *v2IssueListTextKey {
	return &v2IssueListTextKey{examined: f.Examined, filters: f.Filters, routes: f.Routes}
}

type V2IssueFilterSetForTest = v2IssueFilterSet

type V2IssueListTextKeyFieldsForTest struct {
	Examined bool
	Filters  v2IssueFilterSet
	Routes   bool
}

var V2ReaderCutsForTest = v2ReaderCuts

// What the tests of several subjects borrow of this package's private parts. Each goes when the code it
// names has a package of its own.
