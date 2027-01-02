//go:build testhooks

package callerfixture

import (
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
)

var _ = callerWriteRows.Add("callerWriteRows",
	map[string]CallerWrite{
		"POST /api/v2/issues/{key}/check-in/reminders": func(t *testing.T, tour *testserver.RouteTour) CallerSend {
			issueKey, id := testserver.TourDueCheckInOf(t, tour, apitest.TourSession)
			return CallerSend{Target: "/api/v2/issues/" + issueKey + "/check-in/reminders", Body: map[string]any{"check_in_id": id}}
		},
	},
	callerHook("POST /api/v1/check-ins/_test/clock", func(_ *testing.T, _ *testserver.RouteTour, pattern string) CallerSend {
		return CallerSend{Target: pattern, Body: map[string]any{"offset_seconds": 0}}
	}),
)
