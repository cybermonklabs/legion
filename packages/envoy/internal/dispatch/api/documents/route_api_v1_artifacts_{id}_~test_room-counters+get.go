//go:build testhooks

package documents

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/artifacts/{id}/_test/room-counters",
	Caller:      routing.Caller{Kind: routing.CallerSignedIn},
	Sight:       routing.SightPath,
	Description: "Test hook: count this process's room failures, lock-waiting compactions and room closes of a document, the heads its notified and swept catch-ups left, its LISTENs, the issue closes its notifications and its rechecks applied, and the awareness it took from other processes, time its settlement resumptions of it, and read the awareness client entries its room holds now.",
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).getRoomCounters(arg0, arg1)
	},
	TestHook: true,
	ID:       &routing.IDRoute{Reason: "a test hook's document id, naming a live room rather than a stored document"},
	Read:     routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
	Shape:    core.RouteShape{Status: http.StatusOK, Response: docs.RoomCounters{}},
})
