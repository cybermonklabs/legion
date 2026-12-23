package graphcensus_test

import (
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestMain enables misnamed-answer panics and runs the store harness inside cmdtest.Run.
// cmdtest.Run creates the directory for store_drives_test.go's dispatch-seed binary and removes
// it once the tests end. This external package can import api without a cycle through docs and
// graphcensus.
func TestMain(m *testing.M) {
	api.PanicOnMisnamedAbsentForTest()
	os.Exit(cmdtest.Run(func() int { return storetest.Main(m) }))
}
