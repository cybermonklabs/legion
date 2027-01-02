//go:build testhooks

package callerfixture

import (
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/internal/testkit/testcleanup"
)

var _ = callerWriteRows.Add("callerWriteRows", map[string]CallerWrite{
	"POST /api/v2/issues/{key}/notice-comments": func(t *testing.T, tour *testserver.RouteTour) CallerSend {
		made := tour.Issue(t)
		return CallerSend{Target: "/api/v2/issues/" + made.Key + "/notice-comments", Body: map[string]any{
			"body": "A toured notice.\n\n<!-- legion-outbox:7 -->", "actor": model.Actor{Kind: "session", ID: core.LegionDaemonSessionOfForTest(made.Key)},
		}}
	},
})

var _ = callerRequestChanges.Add("callerRequestChanges", map[string]func(CallerRequest) CallerRequest{
	"POST /api/v2/broadcasts": callerBroadcastPlaced,
})

func callerBroadcastPlaced(build CallerRequest) CallerRequest {
	return func(t *testing.T, w *CallerWorld, m CallerMount) func(t *testing.T) CallerBuilt {
		made := build(t, w, m)
		testcleanup.Add(t, w.SessionPlace(t, apitest.TourRecipient))
		return func(t *testing.T) CallerBuilt {
			w.Tour.Project(t)
			built := made(t)
			w.PlaceSession(t, apitest.TourRecipient, built.Target.Project)
			return built
		}
	}
}
