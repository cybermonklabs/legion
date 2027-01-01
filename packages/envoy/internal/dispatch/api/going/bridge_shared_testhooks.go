//go:build testhooks

package going

// What the tests of several subjects borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var AppendGoingEventForTest = appendGoingEvent

var EndGoingRunForTest = endGoingRun

var GoRunGoneForTest = goRunGone

type GoingContextInputForTest = goingContextInput

const GoingGoneBatchForTest = goingGoneBatch

var GoingItemTextForTest = goingItemText

var GoingNextFrameForTest = goingNextFrame

type GoingRequestForTest = GoingRequest

type GoingReviewInputForTest = GoingReviewInput

func GoingRunGoneRemovedForTest(v *goingRunGone) bool { return v.removed }

func GoingRunGoneStatedForTest(v *goingRunGone) bool { return v.stated }

type GoingRunInputForTest = goingRunInput

const GoingStoppedByPersonForTest = goingStoppedByPerson

var SweepGoingRequestsForTest = SweepGoingRequests

var EachGoingRunForTest = eachGoingRun

// What the tests of several subjects borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const GoingCataloguePathForTest = GoingCataloguePath

// What the tests of several subjects borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

// What the tests of several subjects borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var BuildGoingCatalogueForTest = buildGoingCatalogue
