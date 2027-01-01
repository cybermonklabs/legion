//go:build testhooks

package checkkit

// What the tests of routes alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type CiSupersedingRunFieldsForTest struct {
	Id      int64
	Outcome ciSupersession
}

func CloseCheckReadRefusalForTest(v *CloseCheckRead) error { return v.Refusal }

var MarkCISupersessionForTest = MarkCISupersession

func NewCiSupersedingRunForTest(f CiSupersedingRunFieldsForTest) *CiSupersedingRun {
	return &CiSupersedingRun{Id: f.Id, outcome: f.Outcome}
}

const NotCIResultRoleForTest = notCIResultRole

const ReviewerHasTesterForTest = reviewerHasTester

// What the tests of routes alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.
