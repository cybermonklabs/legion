//go:build cipher_test_time_unit

package main

// A broker built with the tag cipher_test_time_unit takes BROKER_TEST_SECOND,
// BROKER_PROJECT_ACCESS_TEST_FAILURE_TTL and BROKER_TEST_GIVE_UP on a development store outside a
// cluster. Only tests build it (buildBrokerWithTestTimeUnit); every other build refuses the three
// settings at start (refuseTestTimeUnitInOrdinaryBuild). The tag's name says "time unit", and it
// carries the test give-up too.
func init() {
	testTimeUnitAllowed = true
}
