// capacity_notice_driver_controls_test.go holds the planted verdict controls the capacity-notice
// driver runs before its cases, on the arm that measures the unchanged product. Each one names the
// verdict the driver's classifier must write for it, and the run's verdicts are trusted only when
// every one of them reads as named. They need no database and no services: they exist to exercise
// the classifier, not the product.
//
// The sixth control is a name that is absent on purpose. A run that reports it as anything other
// than MISSING has a classifier that cannot tell "the test did not run" from "the test passed",
// which is the reading that silently turns an empty run into a green one.
package api

import (
	"os"
	"testing"
)

// capacityNoticeDriverControl skips unless the driver selected this control on purpose, so an
// ordinary package run of the suite does not fail on the planted failures below.
func capacityNoticeDriverControl(t *testing.T) {
	t.Helper()
	if os.Getenv("CAPACITY_NOTICE_DRIVER_CONTROL") == "" {
		t.Skip("planted driver control: selected by the capacity-notice driver alone")
	}
}

func TestCapacityNoticeDriverControlPasses(t *testing.T) {
	capacityNoticeDriverControl(t)
	t.Log("CAPACITY_NOTICE_FIXTURE driver-control-pass")
	t.Log("CAPACITY_NOTICE_ASSERT driver-control-pass")
	t.Log("CAPACITY_NOTICE_DRIVER_CONTROL verdict=PASS")
}

func TestCapacityNoticeDriverControlProductFailure(t *testing.T) {
	capacityNoticeDriverControl(t)
	t.Log("CAPACITY_NOTICE_FIXTURE driver-control-product")
	t.Log("CAPACITY_NOTICE_ASSERT driver-control-product")
	t.Log("CAPACITY_NOTICE_DRIVER_CONTROL verdict=PRODUCT_FAIL")
	t.Fatal("CAPACITY_NOTICE_PRODUCT_FAIL driver-control planted product failure")
}

func TestCapacityNoticeDriverControlSetupStop(t *testing.T) {
	capacityNoticeDriverControl(t)
	t.Log("CAPACITY_NOTICE_FIXTURE driver-control-setup")
	t.Log("CAPACITY_NOTICE_DRIVER_CONTROL verdict=SETUP")
	t.Fatal("planted fixture stop before any assertion ran")
}

func TestCapacityNoticeDriverControlIncompleteAssertion(t *testing.T) {
	capacityNoticeDriverControl(t)
	t.Log("CAPACITY_NOTICE_FIXTURE driver-control-incomplete")
	t.Log("CAPACITY_NOTICE_ASSERT driver-control-incomplete")
	t.Log("CAPACITY_NOTICE_DRIVER_CONTROL verdict=INCOMPLETE")
	t.Log("CAPACITY_NOTICE_INCOMPLETE driver-control the planted assertion could not finish")
	t.Skip("the planted assertion could not finish")
}

func TestCapacityNoticeDriverControlSkips(t *testing.T) {
	capacityNoticeDriverControl(t)
	t.Log("CAPACITY_NOTICE_FIXTURE driver-control-skip")
	t.Log("CAPACITY_NOTICE_DRIVER_CONTROL verdict=SKIP")
	t.Skip("planted skip before any assertion")
}

// There is deliberately no TestCapacityNoticeDriverControlAbsentByDesign in this file. The driver
// selects that name, and the classifier must read MISSING for it.
