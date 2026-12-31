//go:build testhooks

package testserver

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/delivery"
)

func FailedBuild() delivery.CheckStateAtForTest {
	return *delivery.NewCheckStateAtForTest(delivery.CheckStateAtFieldsForTest{Check: "build", State: "no", Reason: "fail", CiCase: "failure", Version: 1})
}
