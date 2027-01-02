//go:build testhooks

package legion

import (
	"time"

	"github.com/sjawhar/envoy/dispatchops/earlierwork"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

// What the tests of rest alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

func NewPreparedPullBasisForTest(f PreparedPullBasisFieldsForTest) *preparedPullBasis {
	return &preparedPullBasis{heads: f.Heads}
}

func NewPreparedPullObservationForTest(f PreparedPullObservationFieldsForTest) *preparedPullObservation {
	return &preparedPullObservation{PreparedPull: f.PreparedPull}
}

var PreparedPullBasisConflictsWithRecordedForTest = preparedPullBasis.conflictsWithRecorded

type PreparedPullBasisFieldsForTest struct {
	Heads []delivery.AttributedHead
}

type PreparedPullCheckInputForTest = earlierwork.PreparedPullCheckInput

var PreparedPullCheckInputValidateForTest = validatePreparedPullCheck

type PreparedPullObservationFieldsForTest struct {
	PreparedPull earlierwork.PreparedPull
}

func PreparedPullObservationPreparedPullForTest(v *preparedPullObservation) earlierwork.PreparedPull {
	return v.PreparedPull
}

func PreparedPullObservationUpdatedAtForTest(v *preparedPullObservation) time.Time {
	return v.updatedAt
}

var ReadPreparedOpenPullForTest = readPreparedOpenPull
