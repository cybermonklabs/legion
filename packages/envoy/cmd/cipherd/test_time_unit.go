//go:build cipher_test_time_unit

package main

// The cipher_test_time_unit build permits the time unit, project-access failure TTL and audit
// page-bound test inputs on a development store outside Kubernetes. Ordinary builds refuse them
// at start (refuseTestTimeUnitInOrdinaryBuild).
func init() {
	testTimeUnitAllowed = true
}
