//go:build testhooks

package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

// TestReportHandlerForTest is the handler of a CI run's test report on s. No route of Dispatch
// serves it yet: the route is declared on Huma after #21792 and #21389 land (INFRA-4843), and until
// then only a test's server mounts the handler, through testserver.TestReportRow.
func TestReportHandlerForTest(s *core.Server) http.HandlerFunc {
	return (&server{Server: s}).postTestReport
}
