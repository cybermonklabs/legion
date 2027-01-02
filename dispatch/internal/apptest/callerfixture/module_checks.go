//go:build testhooks

package callerfixture

import (
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
)

var _ = callerWriteRows.Add("callerWriteRows", map[string]CallerWrite{
	"POST /api/v2/projects/{key}/spec-check-results": func(t *testing.T, tour *testserver.RouteTour) CallerSend {
		key := tour.ProjectOf(t, tour.Issue(t))
		return CallerSend{Target: "/api/v2/projects/" + key + "/spec-check-results", Body: callerPassingResult(t, tour, key)}
	},
})
