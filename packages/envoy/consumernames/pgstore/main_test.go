package pgstore

import (
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestMain takes the binary's slots of the test connection budget of the server testdb.Server
// answers (testdb.MainSlots) before the tests run: pg_test.go's rows make their databases there
// with testdb.DatabaseOn, not through storetest's Run, which takes the slots for the packages that
// run it. Where MainSlots refuses the run, a server URL that does not parse among its causes
// (testdb.Server's error), it exits 1 and runs no test; with no server set, or under -test.list, it
// takes nothing.
func TestMain(m *testing.M) {
	server, _, err := testdb.Server()
	if _, ok := testdb.MainSlots(server, err, 0, 0); !ok {
		os.Exit(1)
	}
	os.Exit(testwait.Run(m))
}
