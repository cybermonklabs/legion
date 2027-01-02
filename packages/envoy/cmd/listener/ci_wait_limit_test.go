//go:build testhooks

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

const ciWaitLimitHead = "1234567890abcdef1234567890abcdef12345678"

func TestCIWaitRefusesACallerPastItsLimitWhileAnotherCallerIsAdmitted(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t)
	routes := ciWaitLimitRoutes(client, newCheckWaitLimits(1, 8))
	settled := publishCIWaitFixture(t, client, ciWaitLimitSubject(43), "example/repo", 43, ciWaitLimitHead)

	first, endFirst := startCIWaitLimitRequest(t, routes, "ada@example.com", 42, "20s")
	testwait.Until(t, "ada's first wait to pull its settlement", func() (string, bool) {
		return pendingCIWaitConsumer(t, client, ciWaitLimitSubject(42))
	})

	refused := askCIWaitLimit(routes, "ada@example.com", 43, "3s")
	requireCIWaitRefusal(t, "ada's second wait", refused, http.StatusTooManyRequests, listenerwire.CodeCheckWaitsCallerFull)
	if got := ciWaitConsumers(t, client); got != 1 {
		t.Fatalf("the stream holds %d check wait consumers after ada's refused wait, want only her first wait's 1", got)
	}

	admitted := askCIWaitLimit(routes, "bob@example.com", 43, "3s")
	if admitted.Code != http.StatusOK || strings.TrimSpace(admitted.Body.String()) != settled {
		t.Fatalf("bob's wait, while ada holds her limit, answered HTTP %d %s, want HTTP 200 %s", admitted.Code, admitted.Body, settled)
	}
	endFirst()
	testwait.Receive(t, "ada's first wait to end", first)
}

func TestCIWaitRefusesAWaitPastTheListenersLimit(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t)
	routes := ciWaitLimitRoutes(client, newCheckWaitLimits(2, 2))
	settled := publishCIWaitFixture(t, client, ciWaitLimitSubject(43), "example/repo", 43, ciWaitLimitHead)

	ada, endAda := startCIWaitLimitRequest(t, routes, "ada@example.com", 42, "20s")
	bob, endBob := startCIWaitLimitRequest(t, routes, "bob@example.com", 44, "20s")
	for _, pr := range []int{42, 44} {
		testwait.Until(t, fmt.Sprintf("the wait on #%d to pull its settlement", pr), func() (string, bool) {
			return pendingCIWaitConsumer(t, client, ciWaitLimitSubject(pr))
		})
	}

	refused := askCIWaitLimit(routes, "carol@example.com", 43, "3s")
	requireCIWaitRefusal(t, "carol's wait on a full listener", refused, http.StatusServiceUnavailable, listenerwire.CodeCheckWaitsFull)
	if got := ciWaitConsumers(t, client); got != 2 {
		t.Fatalf("the stream holds %d check wait consumers after carol's refused wait, want the listener's 2", got)
	}

	endBob()
	testwait.Receive(t, "bob's wait to end", bob)
	admitted := askCIWaitLimit(routes, "carol@example.com", 43, "3s")
	if admitted.Code != http.StatusOK || strings.TrimSpace(admitted.Body.String()) != settled {
		t.Fatalf("carol's wait after bob's ended answered HTTP %d %s, want HTTP 200 %s", admitted.Code, admitted.Body, settled)
	}
	endAda()
	testwait.Receive(t, "ada's wait to end", ada)
}

func TestCIWaitFreesTheConsumerOfAWaitWhoseClientGoesAway(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t)
	routes := ciWaitLimitRoutes(client, newCheckWaitLimits(1, 8))
	settled := publishCIWaitFixture(t, client, ciWaitLimitSubject(43), "example/repo", 43, ciWaitLimitHead)
	server := httptest.NewServer(routes)
	t.Cleanup(server.Close)

	ctx, goAway := context.WithCancel(testwait.Context(t))
	defer goAway()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+ciWaitLimitPath(42, "20s"), nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set(ciWaitLimitPersonHeader, "ada@example.com")
	gone := make(chan error, 1)
	go func() {
		response, err := server.Client().Do(request)
		if err == nil {
			response.Body.Close()
			err = fmt.Errorf("the wait answered HTTP %d before its client went away", response.StatusCode)
		}
		gone <- err
	}()
	name := testwait.Until(t, "ada's wait to pull its settlement", func() (string, bool) {
		return pendingCIWaitConsumer(t, client, ciWaitLimitSubject(42))
	})

	left := time.Now()
	goAway()
	if err := testwait.Receive(t, "ada's client to go away", gone); !errors.Is(err, context.Canceled) {
		t.Fatalf("ada's client ended with %v, want its own cancellation", err)
	}
	testwait.Eventually(t, "the listener to delete the consumer of the wait whose client went away", func() bool {
		_, err := client.JS().ConsumerInfo(bus.Stream, name)
		return errors.Is(err, nats.ErrConsumerNotFound)
	})
	if took := time.Since(left); took >= checkWaitInactive/2 {
		t.Fatalf("the consumer went %s after its client left, want the listener's delete well inside the server's %s inactivity threshold", took, checkWaitInactive)
	}

	again := askCIWaitLimit(routes, "ada@example.com", 43, "3s")
	if again.Code != http.StatusOK || strings.TrimSpace(again.Body.String()) != settled {
		t.Fatalf("ada's next wait after her client went away answered HTTP %d %s, want HTTP 200 %s, her only slot given back", again.Code, again.Body, settled)
	}
}

// ciWaitLimitPersonHeader names the person whose broker token a test request stands for.
const ciWaitLimitPersonHeader = "Test-Ci-Wait-Person"

// ciWaitLimitRoutes serves the check wait under limits, each request as the broker token of the
// person ciWaitLimitPersonHeader names, whose recheck (checkWaitCredentialRefreshKey) passes.
func ciWaitLimitRoutes(client *bus.Client, limits *checkWaitLimits) http.Handler {
	mux := http.NewServeMux()
	registerV1Routes(mux, &listenerDeps{client: client, checkWaitLimits: limits}, "ci-wait-limit", logging.New("ci-wait-limit"))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := withBrokerCaller(r.Context(), ciphertoken.Caller{Person: r.Header.Get(ciWaitLimitPersonHeader)})
		ctx = context.WithValue(ctx, checkWaitCredentialRefreshKey{}, func(context.Context) error { return nil })
		mux.ServeHTTP(w, r.WithContext(ctx))
	})
}

func ciWaitLimitSubject(pr int) string {
	return fmt.Sprintf("notifications.github.example.repo.pr.%d.checks", pr)
}

func ciWaitLimitPath(pr int, timeout string) string {
	return fmt.Sprintf("%s?repo=example%%2Frepo&pr=%d&sha=%s&timeout=%s", listenerwire.CheckWaitPath, pr, ciWaitLimitHead, timeout)
}

func askCIWaitLimit(routes http.Handler, person string, pr int, timeout string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodGet, ciWaitLimitPath(pr, timeout), nil)
	request.Header.Set(ciWaitLimitPersonHeader, person)
	reply := httptest.NewRecorder()
	routes.ServeHTTP(reply, request)
	return reply
}

// startCIWaitLimitRequest starts a wait that holds its slot until end is called.
func startCIWaitLimitRequest(t *testing.T, routes http.Handler, person string, pr int, timeout string) (<-chan *httptest.ResponseRecorder, func()) {
	t.Helper()
	ctx, end := context.WithCancel(testwait.Context(t))
	t.Cleanup(end)
	request := httptest.NewRequestWithContext(ctx, http.MethodGet, ciWaitLimitPath(pr, timeout), nil)
	request.Header.Set(ciWaitLimitPersonHeader, person)
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		reply := httptest.NewRecorder()
		routes.ServeHTTP(reply, request)
		done <- reply
	}()
	return done, end
}

func requireCIWaitRefusal(t *testing.T, what string, reply *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	var answer listenerwire.APIError
	decoded := json.Unmarshal(reply.Body.Bytes(), &answer)
	want := strconv.Itoa(int(checkWaitRetryAfter / time.Second))
	if reply.Code != status || decoded != nil || answer.Code != code || reply.Header().Get("Retry-After") != want {
		t.Fatalf("%s answered HTTP %d, Retry-After %q, %s; want HTTP %d with code %s and Retry-After %s",
			what, reply.Code, reply.Header().Get("Retry-After"), reply.Body, status, code, want)
	}
}

func ciWaitConsumers(t *testing.T, client *bus.Client) int {
	t.Helper()
	count := 0
	for name := range client.JS().ConsumerNames(bus.Stream, nats.Context(testwait.Context(t))) {
		if strings.HasPrefix(name, "ci-wait-") {
			count++
		}
	}
	return count
}
