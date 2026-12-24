package api

import (
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

var _ = moduleRoutes("dispatch-platform",
	"DELETE /api/v1/me/push-subscriptions/{id}",
	"DELETE /api/v2/me/push-subscriptions/{id}",
	"GET /api/v1/me/push",
	"GET /api/v1/request-keys/{key}/received",
	"GET /api/v1/server-processes",
	"GET /api/v2/dashboard-builds",
	"GET /api/v2/events",
	"GET /api/v2/limit-set",
	"GET /api/v2/me/push",
	"GET /api/v2/request-keys/{key}/received",
	"GET /api/v2/server-processes",
	"GET /api/v2/source-maps/{file}",
	"POST /api/v1/live/_test/disconnect",
	"POST /api/v1/live/_test/rotate",
	"POST /api/v1/me/push-subscriptions",
	"POST /api/v1/writes/_test/slow",
	"POST /api/v2/_test/live/disconnect",
	"POST /api/v2/_test/live/rotate",
	"POST /api/v2/_test/writes/slow",
	"POST /api/v2/me/push-subscriptions",
)

var _ = AddReadRowDrives(map[string]rowDrive{
	"GET /api/v1/request-keys/{key}/received": {target: "/api/v1/request-keys/drive-upload/received",
		fromMemory: "it answers this process's count of a body its keyed layer reads now", status: http.StatusNotFound},
	"GET /api/v2/request-keys/{key}/received": {target: "/api/v2/request-keys/drive-upload/received",
		fromMemory: "it answers this process's count of a body its keyed layer reads now", status: http.StatusNotFound},
	"GET /api/v1/me/push": {target: "/api/v1/me/push", status: http.StatusForbidden,
		fromMemory: "the browser gate refuses both tokens before the handler reads the deployment's public key from memory"},
	"GET /api/v2/me/push": {target: "/api/v2/me/push", status: http.StatusForbidden,
		fromMemory: "the browser gate refuses both tokens before the handler reads the deployment's public key from memory"},
	"GET /api/v2/source-maps/{file}": {
		target:     "/api/v2/source-maps/" + driveSourceMap,
		fromMemory: "the drive's store of the dashboard builds' files is a fake that holds its one map in memory",
	},
})

var _ = AddReadRowDriveCopies(map[string]driveCopy{
	"GET /api/v2/dashboard-builds": {from: "GET /api/v1/dashboard/builds", target: "/api/v2/dashboard-builds"},
	"GET /api/v2/events":           {from: "GET /api/v1/events/log", target: "/api/v2/events?after=0"},
	"GET /api/v2/limit-set":        {from: "GET /api/v1/limits", target: "/api/v2/limit-set"},
})

var _ = AddPostCalls(map[string]postCall{
	"POST /api/v1/live/_test/disconnect": noObject,
	"POST /api/v1/live/_test/rotate":     noObject,
	"POST /api/v1/writes/_test/slow":     noObject,
})

var _ = AddRoutesNoSeedAnswers(map[string]string{
	"GET /api/v1/request-keys/{key}/received": "a keyed request whose body this process is still reading",
	"GET /api/v2/request-keys/{key}/received": "a keyed request whose body this process is still reading",
})

var _ = AddTourRefusals(map[string][]tourRefusal{
	"GET /api/v2/source-maps/{file}": {
		{Name: "a name that is no chunk's map", Change: refusalPath("file", "index-tour.js"), Code: apicode.SourceMapNotFound},
	},
})

var _ = AddReadRowDrives(driveAtBothVersions("/server-processes", "/server-processes", `\bfrom\s+server_processes\s+where\s+heartbeat_at\b`))

var _ = AddTourSteps("logs-platform", logsPlatformTourSteps)

func logsPlatformTourSteps() []tourStep {
	alice := tourPerson("alice")
	return []tourStep{
		{
			Method: http.MethodGet, Pattern: "/events", Status: http.StatusOK,
			Setup: func(*testing.T, *routeTour) tourRequest { return tourRequest{As: alice} },
		},
		{
			Method: http.MethodGet, Pattern: "/events", Name: "a page above an id, newest first", Status: http.StatusOK,
			Setup: func(*testing.T, *routeTour) tourRequest {
				return tourRequest{Query: url.Values{"after": {"0"}, "sort": {"-id"}, "limit": {"5"}}, As: alice}
			},
		},
	}
}

var _ = AddTourSteps("misc-platform", miscPlatformTourSteps)

func miscPlatformTourSteps() []tourStep {
	alice := tourPerson("alice")
	asAlice := func(query url.Values) func(*testing.T, *routeTour) tourRequest {
		return func(*testing.T, *routeTour) tourRequest { return tourRequest{Query: query, As: alice} }
	}
	return []tourStep{
		{
			Method: http.MethodGet, Pattern: "/limit-set", Status: http.StatusOK,
			Setup: asAlice(nil),
		},
		{
			Method: http.MethodGet, Pattern: "/dashboard-builds", Status: http.StatusOK,
			Setup: asAlice(nil),
		},
		{
			Method: http.MethodGet, Pattern: "/source-maps/{file}", Status: http.StatusOK,
			Setup: func(*testing.T, *routeTour) tourRequest {
				return tourRequest{Path: map[string]string{"file": tourSourceMap}, As: alice}
			},
			Missing: []tourMissing{{Param: "file", Value: "index-unstored.js.map", Code: apicode.SourceMapNotFound}},
		},
		{
			Method: http.MethodGet, Pattern: "/request-keys/{key}/received", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				key := "tour-" + uuid.NewString()
				body, stop := tour.served.receiving.start(model.CanonicalLogin("alice"), key,
					io.NopCloser(strings.NewReader("arriving")), int64(len("arriving")))
				testcleanup.Add(t, stop)
				if _, err := io.CopyN(io.Discard, body, 3); err != nil {
					t.Fatal(err)
				}
				return tourRequest{Path: map[string]string{"key": key}, As: alice}
			},
		},
	}
}

var _ = AddTourSteps("server-processes", serverProcessesTourSteps)

func serverProcessesTourSteps() []tourStep {
	return []tourStep{{
		Method: http.MethodGet, Pattern: "/server-processes", Status: http.StatusOK,
		Setup: func(*testing.T, *routeTour) tourRequest {
			return tourRequest{As: tourPerson("alice")}
		},
	}}
}

var _ = AddTourSteps("me-platform", mePlatformTourSteps)

func mePlatformTourSteps() []tourStep {
	alice := tourPerson("alice")
	return []tourStep{
		{
			Method: http.MethodGet, Pattern: "/me/push", Status: http.StatusOK,
			Setup: func(*testing.T, *routeTour) tourRequest { return tourRequest{As: alice} },
		},
		{
			Method: http.MethodPost, Pattern: "/me/push-subscriptions", Status: http.StatusOK,
			Setup: func(*testing.T, *routeTour) tourRequest {
				return tourRequest{As: alice, Header: http.Header{"Origin": {testServerURL}}, Body: pushTestBody(pushTestEndpoint, "Phone")}
			},
		},
		{
			Method: http.MethodDelete, Pattern: "/me/push-subscriptions/{id}", Status: http.StatusNoContent,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				registered := pushTestRequest(t, tour.handler, http.MethodPost, pushSubscriptionsPath, "alice", testServerURL, pushTestBody(pushTestEndpoint, "Phone"))
				requirePushAnswer(t, registered, http.StatusOK, "")
				return tourRequest{Path: map[string]string{"id": pushTestEndpointID}, As: alice}
			},
			Missing: []tourMissing{{Param: "id", Value: strings.Repeat("A", 43), Code: apicode.PushSubscriptionNotFound}},
		},
	}
}
