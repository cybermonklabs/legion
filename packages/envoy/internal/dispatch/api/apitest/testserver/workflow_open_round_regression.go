//go:build testhooks

package testserver

import (
	"github.com/sjawhar/envoy/internal/dispatch/api"
)

func FailedBuild() api.CheckStateAtForTest {
	return *api.NewCheckStateAtForTest(api.CheckStateAtFieldsForTest{Check: "build", State: "no", Reason: "fail", CiCase: "failure", Version: 1})
}
