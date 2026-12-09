package storetest

import (
	"os"
	"testing"
)

// TestMain is the package's one: RunWithOwnServers, which has initdb make the one untouched data
// directory OwnServer copies for each server it starts before any test runs, and removes it once
// every test has run, before the binary exits.
//
// The child TestABuilderBehindAHeldTemplateLockGivesUpNamingIt runs (testwait.RunChild, with
// lockWaitChildURL set) runs that row's child half alone, which calls no OwnServer, so there
// TestMain makes no directory and only runs the tests.
func TestMain(m *testing.M) {
	if os.Getenv(lockWaitChildURL) != "" {
		os.Exit(m.Run())
	}
	os.Exit(RunWithOwnServers(m))
}
