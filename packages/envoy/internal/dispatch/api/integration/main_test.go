// Package integration_test holds the tests that use the Dispatch API as another package does:
// through what package api exports, with the routes that import it. They are a package of their own
// because an external test package of api (package api_test) makes each build that reads it compile
// api again with all of api's own test files, and routes with it.
package integration_test

import (
	"fmt"
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestMain holds these tests to the checks that api's own TestMain sets for every database and
// every answer of a run.
func TestMain(m *testing.M) {
	api.PanicOnMisnamedAbsentForTest()
	storetest.SetDefaultParallel()
	storetest.SetDefaultDecorators(asof.Decorate, apitest.PanicOnRefusalAtCut)
	if err := apitest.SendDefaultLoggerToFile(os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR")); err != nil {
		fmt.Fprintf(os.Stderr, "dispatch api integration tests: %v\n", err)
		os.Exit(1)
	}
	os.Exit(storetest.Main(m))
}
