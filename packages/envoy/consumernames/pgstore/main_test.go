package pgstore

import (
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMain(m *testing.M) {
	server, _, err := testdb.Server()
	if _, ok := testdb.MainSlots(server, err, 0, 0); !ok {
		os.Exit(1)
	}
	os.Exit(testwait.Run(m))
}
