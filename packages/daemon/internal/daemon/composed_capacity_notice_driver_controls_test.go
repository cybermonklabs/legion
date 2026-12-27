//go:build e2e

package daemon

import (
	"os"
	"testing"
)

// The capacity-notice driver writes one verdict per case: PASS, PRODUCT_FAIL, SETUP, INCOMPLETE,
// SKIP, MISSING or NO RESULT. These controls make the driver emit each of them in the same run
// that measures the product, so a reader can see the vocabulary is live rather than declared. A
// control runs only when the driver asks for it by name and sets the variable below; a plain
// package run skips them.
const capacityNoticeDriverControlEnv = "CAPACITY_NOTICE_DRIVER_CONTROL"

func capacityNoticeDriverControl(t *testing.T) {
	t.Helper()
	if os.Getenv(capacityNoticeDriverControlEnv) != "1" {
		t.Skip("the capacity-notice driver selects its own verdict controls by name")
	}
}

// Expected verdict: PASS.
func TestCapacityNoticeDriverControlPasses(t *testing.T) {
	capacityNoticeDriverControl(t)
	t.Log("CAPACITY_NOTICE_DRIVER_CONTROL verdict=PASS")
}

// Expected verdict: PRODUCT_FAIL. It reaches its assertion and the assertion fails.
func TestCapacityNoticeDriverControlProductFailure(t *testing.T) {
	capacityNoticeDriverControl(t)
	t.Log("CAPACITY_NOTICE_ASSERT driver-control-product")
	t.Log("CAPACITY_NOTICE_DRIVER_CONTROL verdict=PRODUCT_FAIL")
	t.Fatal("CAPACITY_NOTICE_PRODUCT_FAIL driver-control planted product failure")
}

// Expected verdict: SETUP. It marks its phases, then stops in its fixture before any assertion
// is reached, as a fixture or service stop does, and names no product failure.
func TestCapacityNoticeDriverControlSetupStop(t *testing.T) {
	capacityNoticeDriverControl(t)
	t.Log("CAPACITY_NOTICE_FIXTURE driver-control-setup")
	t.Log("CAPACITY_NOTICE_DRIVER_CONTROL verdict=SETUP")
	t.Fatal("planted fixture stop before any assertion ran")
}

// Expected verdict: INCOMPLETE. It reaches its assertion and then cannot complete it.
func TestCapacityNoticeDriverControlIncompleteAssertion(t *testing.T) {
	capacityNoticeDriverControl(t)
	t.Log("CAPACITY_NOTICE_ASSERT driver-control-incomplete")
	t.Log("CAPACITY_NOTICE_DRIVER_CONTROL verdict=INCOMPLETE")
	t.Skip("CAPACITY_NOTICE_INCOMPLETE driver-control the planted assertion could not finish")
}

// Expected verdict: SKIP. It declines before any assertion and claims nothing.
func TestCapacityNoticeDriverControlSkips(t *testing.T) {
	capacityNoticeDriverControl(t)
	t.Log("CAPACITY_NOTICE_DRIVER_CONTROL verdict=SKIP")
	t.Skip("planted skip with no incomplete assertion")
}
