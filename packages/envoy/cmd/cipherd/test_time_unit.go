//go:build cipher_test_time_unit

package main

import "os"

func init() {
	testTimeUnitAllowed = true
	testNATSLoginClockPath = os.Getenv(testNATSLoginClockFile)
}
