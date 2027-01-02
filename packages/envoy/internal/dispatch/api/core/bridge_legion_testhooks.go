//go:build testhooks

package core

import (
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// What the tests of legion alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type CheckStateCIFieldsForTest struct {
	Ci     *model.CheckCI
	Result *displaymodel.CheckResult
}

func DeliveryLiveSpecIssueForTest(v *deliveryLiveSpec) string { return v.issue }

// What the tests of legion alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.
