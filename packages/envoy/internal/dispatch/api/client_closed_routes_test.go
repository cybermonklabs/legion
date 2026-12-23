package api

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/sjawhar/envoy/internal/testwait"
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

func closedClientRequest(route apiRoute, sender closedClientSender, row int) *http.Request {
	var body io.Reader = http.NoBody
	if route.Method != http.MethodGet {
		body = strings.NewReader(routeProbeBody(route))
	}
	request := httptest.NewRequest(route.Method, readOnlyProbePath(route.Pattern), body)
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

// TestEveryRouteLogsARequestItsClientClosedWithNoErrorLine holds R6 over its class, every row of
// the table (s.routes()), at each version that mounts it: each row is built into its own chain as
// register builds it (routeHandler, with the route's keyed replay), and sent, by each caller of
// closedClientSenders, a request whose client closed before it was served. A client that leaves
// is no fault of the server's, so no row may write a level=ERROR line for it, and its request line
// may not read 500: the line reads 499 where an answer the close cut off is logged (accesslog's
// StatusClientClosed), and what a row answered before the close could matter keeps its own
// status. Each request is read against the log it wrote while it ran and while any work it
// detached ran after it: exactly one request line, which a row that wrote none fails as well.
//
// The table is the one a deployment serves, test hooks out. It swaps the default logger for
// the walk, so it is not parallel; a row is counted once its request has been read, and the count
// is held to the rows the registered server mounts (its two route indexes, /api/v1's and
// /api/v2's), so a walk that skipped a row, or walked none, fails.
//
// If this test fails because it is brittle, delete it.
//
// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it swaps the default logger (captureLog, logtest.SetDefault).
func TestEveryRouteLogsARequestItsClientClosedWithNoErrorLine(t *testing.T) {
	_, _, _, served := newRegisteredTestServer(t, testServerOptions{})
	logged := captureLog(t)

	walked, requests := 0, 0
	var failures []string
	for row, route := range served.routes() {
		name := route.Method + " " + route.Pattern
		handler := served.routeHandler(route)
		for _, sender := range closedClientSenders {
			if sender.keyedOnly && !keyedMethod(route) {
				continue
			}
			requests++
			mark := logged.Len()
			response, panicked := serveClosedClient(t, name+" as "+sender.name, handler, closedClientRequest(route, sender, row))
			testwait.Returns(t, name+" as "+sender.name+": the work it detached to end", served.detached.Wait)

			written := logged.String()[mark:]
			requestLines := accesslogtest.Lines(written)
			faults := errorLinesIn(written)
			var wrong []string
			if panicked != nil {
				wrong = append(wrong, fmt.Sprintf("panicked with %v", panicked))
			}
			switch {
			case len(requestLines) != 1:
				wrong = append(wrong, fmt.Sprintf("wrote %d request lines, want one (answered %d)", len(requestLines), response.Code))
			case strings.Contains(requestLines[0], "status=500"):
				wrong = append(wrong, "its request line reads status=500: "+requestLines[0])
			}
			for _, line := range faults {
				wrong = append(wrong, "wrote "+line)
			}
			if len(wrong) > 0 {
				failures = append(failures, fmt.Sprintf("%s as %s: %s", name, sender.name, strings.Join(wrong, "; ")))
			}
		}
		walked++
	}

	if mounted := len(served.routeIndex) + len(served.routeIndexV2); walked == 0 || walked != mounted {
		t.Fatalf("walked %d rows, want every one of the %d the server mounts", walked, mounted)
	}
	if len(failures) > 0 {
		t.Errorf("%d of the %d requests a client closed, over %d rows, wrote an ERROR line or a request line of 500:\n%s",
			len(failures), requests, walked, strings.Join(failures, "\n"))
	}
	t.Logf("walked %d rows of the table with %d requests their clients closed", walked, requests)
}
