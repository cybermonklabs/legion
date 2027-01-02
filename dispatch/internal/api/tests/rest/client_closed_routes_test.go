//go:build testhooks

package rest_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/accesslog/accesslogtest"
	"github.com/cybermonklabs/legion/dispatch/internal/api"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/api/usecases"
	"github.com/cybermonklabs/legion/dispatch/internal/apptest"
	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
)

type closedClientSender struct {
	name      string
	keyedOnly bool
	sign      func(request *http.Request, row int)
}

var closedClientSenders = []closedClientSender{
	{
		name: "a person",
		sign: func(request *http.Request, _ int) { request.Header.Set("X-Dispatch-User", "alice") },
	},
	{
		name: "a session under the deployment's token",
		sign: func(request *http.Request, _ int) { request.Header.Set("Authorization", "Bearer agent-token") },
	},
	{
		name:      "a session under the deployment's token, with an Idempotency-Key",
		keyedOnly: true,
		sign: func(request *http.Request, row int) {
			request.Header.Set("Authorization", "Bearer agent-token")
			request.Header.Set(contracts.IdempotencyKeyHeader, fmt.Sprintf("client-closed-probe-%d", row))
		},
	},
}

func closedClientRequest(route core.ApiRouteForTest, sender closedClientSender, row int) *http.Request {
	var body io.Reader = http.NoBody
	if route.Method != http.MethodGet {
		body = strings.NewReader(testserver.RouteProbeBody(route))
	}
	request := httptest.NewRequest(route.Method, testserver.ReadOnlyProbePath(route.Pattern), body)
	if route.Method != http.MethodGet {
		request.Header.Set("Content-Type", "application/json")
	}
	sender.sign(request, row)
	closed, closeClient := context.WithCancel(request.Context())
	closeClient()
	return request.WithContext(closed)
}

func serveClosedClient(t *testing.T, name string, handler http.Handler, request *http.Request) (*httptest.ResponseRecorder, any) {
	t.Helper()
	response := httptest.NewRecorder()
	var panicked any
	testwait.Returns(t, name+" to answer a request its client closed", func() {
		defer func() { panicked = recover() }()
		handler.ServeHTTP(response, request)
	})
	return response, panicked
}

// If this test fails because it is brittle, delete it.
// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it swaps the default logger (captureLog, logtest.SetDefault).
func TestEveryRouteLogsARequestItsClientClosedWithNoErrorLine(t *testing.T) {
	handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Register: apptest.RegisterModules})
	logged := apitest.CaptureLog(t)
	visits := apptest.VisitsOf(t, false, apptest.EveryRoute)

	walked, requests := 0, 0
	var failures []string
	for row, route := range testserver.ServedRoutes(served) {
		name := route.Method + " " + route.Pattern
		for _, sender := range closedClientSenders {
			if sender.keyedOnly && !usecases.KeyedMethodForTest(route) {
				continue
			}
			requests++
			mark := logged.Len()
			response, panicked := serveClosedClient(t, name+" as "+sender.name, handler, closedClientRequest(route, sender, row))
			testwait.Returns(t, name+" as "+sender.name+": the work it detached to end", api.ServerDetachedForTest(served).Wait)

			written := logged.String()[mark:]
			requestLines := accesslogtest.Lines(written)
			faults := apitest.ErrorLinesIn(written)
			var wrong []string
			if panicked != nil {
				wrong = append(wrong, fmt.Sprintf("panicked with %v", panicked))
			}
			switch {
			case len(requestLines) != 1:
				wrong = append(wrong, fmt.Sprintf("wrote %d request lines, want one (answered %d)", len(requestLines), response.Code))
			case accesslogtest.Field(requestLines[0], "route") != route.Pattern:
				wrong = append(wrong, "another route answered: "+requestLines[0])
			case accesslogtest.Field(requestLines[0], "status") == "500":
				wrong = append(wrong, "its request line reads status 500: "+requestLines[0])
			}
			for _, line := range faults {
				wrong = append(wrong, "wrote "+line)
			}
			if len(wrong) > 0 {
				failures = append(failures, fmt.Sprintf("%s as %s: %s", name, sender.name, strings.Join(wrong, "; ")))
			}
		}
		visits.Add(route)
		walked++
	}

	if mounted := api.ServerMountedRoutesForTest(served); walked == 0 || walked != mounted {
		t.Fatalf("walked %d rows, want every one of the %d the server mounts", walked, mounted)
	}
	if len(failures) > 0 {
		t.Errorf("%d of the %d requests a client closed, over %d rows, wrote an ERROR line or a request line of 500:\n%s",
			len(failures), requests, walked, strings.Join(failures, "\n"))
	}
	t.Logf("walked %d rows of the table with %d requests their clients closed", walked, requests)
}
