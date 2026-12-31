//go:build testhooks

package testserver

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
)

type CiReadsRoute struct {
	Name, Pattern string
	Path          func(issue string) string
}

var CiReadsRoutes = []CiReadsRoute{
	{"v1 results", "/api/v1/issues/{key}/results", func(issue string) string { return "/api/v1/issues/" + issue + "/results" }},
	{"v2 checks", "/api/v2/issues/{key}/checks", func(issue string) string { return "/api/v2/issues/" + issue + "/checks" }},
}

func (route CiReadsRoute) Checks(t *testing.T, handler http.Handler, issue string) map[string]displaymodel.CheckBlock {
	t.Helper()
	var read apitest.IssueResults
	if route.Pattern == CiReadsRoutes[0].Pattern {
		read = apitest.ReadResults(t, handler, issue)
	} else {
		read = ReadChecksV2(t, handler, issue)
	}
	checks := make(map[string]displaymodel.CheckBlock, len(read.Checks))
	for _, check := range read.Checks {
		checks[check.BlockID] = check
	}
	return checks
}
