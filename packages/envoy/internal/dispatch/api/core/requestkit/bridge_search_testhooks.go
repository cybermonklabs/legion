//go:build testhooks

package requestkit

// What the tests of search alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var MisnamedAbsentForTest = misnamedAbsent

var RouteOwnerRulesForTest = ownerRulesOf

var (
	IndexesSplittingReadersForTest = IndexesSplittingReaders

	RowVisibilityAdmittedForTest = RowVisibilityAdmitted
)
