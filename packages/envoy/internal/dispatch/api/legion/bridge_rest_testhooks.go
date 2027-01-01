//go:build testhooks

package legion

import (
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
)

// What the tests of rest alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

func NewPreparedPullBasisForTest(f PreparedPullBasisFieldsForTest) *preparedPullBasis {
	return &preparedPullBasis{heads: f.Heads}
}

func NewPreparedPullObservationForTest(f PreparedPullObservationFieldsForTest) *preparedPullObservation {
	return &preparedPullObservation{preparedPull: f.PreparedPull}
}

var PreparedPullBasisConflictsWithRecordedForTest = preparedPullBasis.conflictsWithRecorded

type PreparedPullBasisFieldsForTest struct {
	Heads []delivery.AttributedHead
}

type PreparedPullCheckInputForTest = preparedPullCheckInput

var PreparedPullCheckInputValidateForTest = preparedPullCheckInput.validate

var PreparedPullCommitForTest = preparedPullCommit

type PreparedPullObservationFieldsForTest struct {
	PreparedPull preparedPull
}

func PreparedPullObservationPreparedPullForTest(v *preparedPullObservation) preparedPull {
	return v.preparedPull
}

func PreparedPullObservationUpdatedAtForTest(v *preparedPullObservation) time.Time {
	return v.updatedAt
}

var ReadPreparedOpenPullForTest = readPreparedOpenPull

// What the tests of rest alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var OneFileOfEachKindForTest = oneFileOfEachKind

// What the tests of rest alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.
