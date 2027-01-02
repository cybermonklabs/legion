//go:build testhooks

package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/testexec"
)

const eventWaitLimitSubject = "notifications.github.example.repo.pr.42.comment"

func TestEventWaitRefusesACallerPastItsLimitWhileAnotherCallerIsServed(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t)
	routes := eventWaitLimitRoutes(client, newCheckWaitLimits(1, 8), newCICopyWaitLimits(8, 8))
	since := time.Now().UTC()
	served, _ := publishEventWaitFixture(t, client, eventWaitLimitSubject, `{"repo":"example/repo","key":"served"}`)

	first, endFirst := startEventWaitLimitRequest(t, routes, "ada@example.com", eventWaitPath(eventWaitLimitSubject, since, "20s", "match", "key=never"))
	testwait.Until(t, "ada's first event wait to pull", func() (string, bool) {
		return pendingEventWaitConsumer(t, client, bus.Stream, eventWaitLimitSubject)
	})

	refused := askEventWaitLimit(routes, "ada@example.com", eventWaitPath(eventWaitLimitSubject, since, "3s", "match", "key=served"))
	requireCIWaitRefusal(t, "ada's second event wait", refused, http.StatusTooManyRequests, listenerwire.CodeCheckWaitsCallerFull)
	if got := eventWaitConsumers(t, client, bus.Stream); got != 1 {
		t.Fatalf("the stream holds %d event wait consumers after ada's refused wait, want only her first wait's 1", got)
	}

	admitted := askEventWaitLimit(routes, "bob@example.com", eventWaitPath(eventWaitLimitSubject, since, "3s", "match", "key=served"))
	if admitted.Code != http.StatusOK || strings.TrimSpace(admitted.Body.String()) != served {
		t.Fatalf("bob's event wait, while ada holds her limit, answered HTTP %d %s, want HTTP 200 %s", admitted.Code, admitted.Body, served)
	}
	endFirst()
	testwait.Receive(t, "ada's first event wait to end", first)
}

// A check wait and an event wait on the notification stream take their places in one pool: a caller's check wait counts
// against the limit her event wait meets, and check waits and event waits together fill the listener's.
func TestCheckWaitsAndEventWaitsShareOneLimit(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t)
	routes := eventWaitLimitRoutes(client, newCheckWaitLimits(1, 2), newCICopyWaitLimits(8, 8))
	settled := publishCIWaitFixture(t, client, ciWaitLimitSubject(43), "example/repo", 43, ciWaitLimitHead)
	since := time.Now().UTC()
	served, _ := publishEventWaitFixture(t, client, eventWaitLimitSubject, `{"repo":"example/repo","key":"served"}`)
	event := eventWaitPath(eventWaitLimitSubject, since, "3s", "match", "key=served")

	check, endCheck := startCIWaitLimitRequest(t, routes, "ada@example.com", 42, "20s")
	testwait.Until(t, "ada's check wait to pull its settlement", func() (string, bool) {
		return pendingCIWaitConsumer(t, client, ciWaitLimitSubject(42))
	})
	refused := askEventWaitLimit(routes, "ada@example.com", event)
	requireCIWaitRefusal(t, "ada's event wait while she holds a check wait", refused, http.StatusTooManyRequests, listenerwire.CodeCheckWaitsCallerFull)

	held, endHeld := startEventWaitLimitRequest(t, routes, "bob@example.com", eventWaitPath(eventWaitLimitSubject, since, "20s", "match", "key=never"))
	testwait.Until(t, "bob's event wait to pull", func() (string, bool) {
		return pendingEventWaitConsumer(t, client, bus.Stream, eventWaitLimitSubject)
	})
	requireCIWaitRefusal(t, "carol's check wait while a check wait and an event wait fill the listener",
		askCIWaitLimit(routes, "carol@example.com", 43, "3s"), http.StatusServiceUnavailable, listenerwire.CodeCheckWaitsFull)
	requireCIWaitRefusal(t, "carol's event wait while a check wait and an event wait fill the listener",
		askEventWaitLimit(routes, "carol@example.com", event), http.StatusServiceUnavailable, listenerwire.CodeCheckWaitsFull)

	endHeld()
	testwait.Receive(t, "bob's event wait to end", held)
	if admitted := askCIWaitLimit(routes, "carol@example.com", 43, "3s"); admitted.Code != http.StatusOK || strings.TrimSpace(admitted.Body.String()) != settled {
		t.Fatalf("carol's check wait after bob's event wait ended answered HTTP %d %s, want HTTP 200 %s", admitted.Code, admitted.Body, settled)
	}
	endCheck()
	testwait.Receive(t, "ada's check wait to end", check)
	if admitted := askEventWaitLimit(routes, "ada@example.com", event); admitted.Code != http.StatusOK || strings.TrimSpace(admitted.Body.String()) != served {
		t.Fatalf("ada's event wait after her check wait ended answered HTTP %d %s, want HTTP 200 %s", admitted.Code, admitted.Body, served)
	}
}

// An event wait on the CI copy stream takes its place in a pool of its own: past its limits it is refused with the same
// answers, while the caller's and the listener's places among the waits on the notification stream stay free.
func TestEventWaitOnTheCICopyStreamMeetsItsOwnLimit(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t)
	addEventWaitCopyStreams(t, client.JS())
	since := time.Now().UTC() // a copy stream created after a wait's start is refused with 410
	eventWaitGitHub(t, client, true)(t, 1, checkRunDelivery("lint", 10))
	served, _ := publishEventWaitFixture(t, client, eventWaitLimitSubject, `{"repo":"example/repo","key":"served"}`)
	routes := eventWaitLimitRoutes(client, newCheckWaitLimits(1, 1), newCICopyWaitLimits(1, 1))
	lint := eventWaitPath(eventWaitCopySubject, since, "3s", "match", "check_run.name=lint")

	held, endHeld := startEventWaitLimitRequest(t, routes, "ada@example.com", eventWaitPath(eventWaitCopySubject, since, "20s", "match", "check_run.name=never"))
	testwait.Until(t, "ada's event wait to pull from the CI copy stream", func() (string, bool) {
		return pendingEventWaitConsumer(t, client, cievidence.CopiesStream, eventWaitCopyFilter)
	})
	requireCIWaitRefusal(t, "ada's second wait on the CI copy stream", askEventWaitLimit(routes, "ada@example.com", lint),
		http.StatusTooManyRequests, listenerwire.CodeCheckWaitsCallerFull)
	requireCIWaitRefusal(t, "bob's wait on the CI copy stream while ada's fills its pool", askEventWaitLimit(routes, "bob@example.com", lint),
		http.StatusServiceUnavailable, listenerwire.CodeCheckWaitsFull)
	if got := eventWaitConsumers(t, client, cievidence.CopiesStream); got != 1 {
		t.Fatalf("the CI copy stream holds %d event wait consumers after the refused waits, want only ada's 1", got)
	}
	admitted := askEventWaitLimit(routes, "ada@example.com", eventWaitPath(eventWaitLimitSubject, since, "3s", "match", "key=served"))
	if admitted.Code != http.StatusOK || strings.TrimSpace(admitted.Body.String()) != served {
		t.Fatalf("ada's event wait on the notification stream, while she fills the CI copy stream's pool, answered HTTP %d %s, want HTTP 200 %s",
			admitted.Code, admitted.Body, served)
	}

	endHeld()
	testwait.Receive(t, "ada's wait on the CI copy stream to end", held)
	requireCheckRunCopy(t, askEventWaitLimit(routes, "bob@example.com", lint), 10)
}

// A wait on the CI copy stream whose consumer the listener could not delete keeps its place in that stream's pool while
// the consumer stays, as a check wait's does, while another caller is admitted. The listener asks the CI copy stream again
// every checkWaitRetryAfter, and a read that finds the consumer gone frees the place.
func TestEventWaitKeepsTheCICopyPlaceOfAConsumerItCouldNotDelete(t *testing.T) {
	t.Parallel()
	_, uri := testnats.StartConfig(t, `jetstream {}
authorization {
  users = [
    { user: admin, password: admin, permissions: { publish: { allow: [">"] }, subscribe: { allow: [">"] } } },
    { user: nodelete, password: nodelete, permissions: { publish: { allow: [">"], deny: ["$JS.API.CONSUMER.DELETE.`+cievidence.CopiesStream+`.*"] }, subscribe: { allow: [">"] } } }
  ]
}
`, []string{"-js"}, false)
	admin := setupPublishTestClientOn(t, asUser(t, uri, "admin"))
	addEventWaitCopyStreams(t, admin.JS())
	since := time.Now().UTC()
	eventWaitGitHub(t, admin, true)(t, 1, checkRunDelivery("lint", 10))
	client, err := bus.Connect([]string{asUser(t, uri, "nodelete")}, heldClient(t, bus.WithReplicas(1))...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	routes := eventWaitLimitRoutes(client, newCheckWaitLimits(1, 8), newCICopyWaitLimits(1, 8))
	lint := eventWaitPath(eventWaitCopySubject, since, "3s", "match", "check_run.name=lint")

	requireCheckRunCopy(t, askEventWaitLimit(routes, "ada@example.com", lint), 10)
	ended := time.Now()
	names := eventWaitConsumerNames(t, admin, cievidence.CopiesStream)
	if len(names) != 1 {
		t.Fatalf("the CI copy stream holds the event wait consumers %q after ada's first wait, want its 1, whose delete NATS denied", names)
	}
	requireCIWaitRefusal(t, "ada's wait while her first wait's consumer stays", askEventWaitLimit(routes, "ada@example.com", lint),
		http.StatusTooManyRequests, listenerwire.CodeCheckWaitsCallerFull)
	requireCheckRunCopy(t, askEventWaitLimit(routes, "bob@example.com", lint), 10)

	recheck := time.NewTimer(time.Until(ended.Add(checkWaitRetryAfter + 2*time.Second)))
	defer recheck.Stop()
	testwait.Receive(t, "the listener's first recheck of ada's consumer", recheck.C)
	requireCIWaitRefusal(t, "ada's wait after the listener's recheck found her first wait's consumer", askEventWaitLimit(routes, "ada@example.com", lint),
		http.StatusTooManyRequests, listenerwire.CodeCheckWaitsCallerFull)
	if _, err := admin.JS().ConsumerInfo(cievidence.CopiesStream, names[0]); err != nil {
		t.Fatalf("ada's first wait's consumer %s after the listener's recheck: %v, want it still on the CI copy stream", names[0], err)
	}

	if err := admin.JS().DeleteConsumer(cievidence.CopiesStream, names[0]); err != nil {
		t.Fatalf("delete ada's first wait's consumer %s: %v", names[0], err)
	}
	gone := time.Now()
	for {
		again := askEventWaitLimit(routes, "ada@example.com", lint)
		if again.Code == http.StatusOK {
			requireCheckRunCopy(t, again, 10)
			if waited := time.Since(gone); waited > checkWaitRetryAfter+5*time.Second {
				t.Fatalf("ada's wait was admitted %s after her first wait's consumer went, want within one recheck (%s)", waited, checkWaitRetryAfter)
			}
			break
		}
		requireCIWaitRefusal(t, "ada's wait before the listener reads that her first wait's consumer went", again, http.StatusTooManyRequests, listenerwire.CodeCheckWaitsCallerFull)
		if waited := time.Since(gone); waited > checkWaitRetryAfter+5*time.Second {
			t.Fatalf("ada's wait was still refused %s after her first wait's consumer went, want it admitted within one recheck (%s)", waited, checkWaitRetryAfter)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

func TestEventWaitFreesTheConsumerOfAWaitWhoseClientGoesAway(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t)
	routes := eventWaitLimitRoutes(client, newCheckWaitLimits(1, 8), newCICopyWaitLimits(1, 8))
	since := time.Now().UTC()
	served, _ := publishEventWaitFixture(t, client, eventWaitLimitSubject, `{"repo":"example/repo","key":"served"}`)
	handled := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		routes.ServeHTTP(w, r)
		close(handled)
	}))
	t.Cleanup(server.Close)

	ctx, goAway := context.WithCancel(testwait.Context(t))
	defer goAway()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+eventWaitPath(eventWaitLimitSubject, since, "10m", "match", "key=never"), nil)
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
	name := testwait.Until(t, "ada's event wait to pull", func() (string, bool) {
		return pendingEventWaitConsumer(t, client, bus.Stream, eventWaitLimitSubject)
	})

	left := time.Now()
	goAway()
	if err := testwait.Receive(t, "ada's client to go away", gone); !errors.Is(err, context.Canceled) {
		t.Fatalf("ada's client ended with %v, want its own cancellation", err)
	}
	testwait.Eventually(t, "the listener to delete the consumer of the event wait whose client went away", func() bool {
		_, err := client.JS().ConsumerInfo(bus.Stream, name)
		return errors.Is(err, nats.ErrConsumerNotFound)
	})
	testwait.Receive(t, "the listener's handler of the wait to return", handled)
	if took := time.Since(left); took >= 15*time.Second {
		t.Fatalf("the consumer went and the handler returned %s after its client left, want the listener's delete at once, well inside the server's %s inactivity threshold", took, checkWaitInactive)
	}

	again := askEventWaitLimit(routes, "ada@example.com", eventWaitPath(eventWaitLimitSubject, since, "3s", "match", "key=served"))
	if again.Code != http.StatusOK || strings.TrimSpace(again.Body.String()) != served {
		t.Fatalf("ada's next event wait after her client went away answered HTTP %d %s, want HTTP 200 %s, her only place given back", again.Code, again.Body, served)
	}
}

// net/http notices a client that goes away only once the request's body is read to its end, so an event wait with a body
// would keep its place and its consumer after its client left. The listener refuses such a wait at once, and it holds no
// place and makes no consumer.
func TestEventWaitRefusesAWaitWithABodyAndHoldsNothingForIt(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t)
	routes := eventWaitLimitRoutes(client, newCheckWaitLimits(1, 8), newCICopyWaitLimits(1, 8))
	since := time.Now().UTC()
	served, _ := publishEventWaitFixture(t, client, eventWaitLimitSubject, `{"repo":"example/repo","key":"served"}`)
	server := httptest.NewServer(routes)
	t.Cleanup(server.Close)

	for _, body := range []string{"Content-Length: 2\r\n\r\n{}", "Transfer-Encoding: chunked\r\n\r\n2\r\n{}\r\n0\r\n\r\n"} {
		conn, err := net.Dial("tcp", server.Listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fmt.Fprintf(conn, "GET %s HTTP/1.1\r\nHost: listener\r\n%s: ada@example.com\r\nContent-Type: application/json\r\n%s",
			eventWaitPath(eventWaitLimitSubject, since, "20s", "match", "key=never"), ciWaitLimitPersonHeader, body); err != nil {
			t.Fatal(err)
		}
		if err := conn.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
			t.Fatal(err)
		}
		response, err := http.ReadResponse(bufio.NewReader(conn), nil)
		if err != nil {
			conn.Close()
			t.Fatalf("ada's event wait with the body %q gave no answer within 5 s, so it waits: %v", body, err)
		}
		answer, _ := io.ReadAll(response.Body)
		response.Body.Close()
		conn.Close()
		if response.StatusCode != http.StatusBadRequest {
			t.Fatalf("ada's event wait with the body %q answered HTTP %d %s, want HTTP 400", body, response.StatusCode, answer)
		}
		if got := eventWaitConsumers(t, client, bus.Stream); got != 0 {
			t.Fatalf("the stream holds %d event wait consumers after the refused wait with the body %q, want 0", got, body)
		}
	}
	again := askEventWaitLimit(routes, "ada@example.com", eventWaitPath(eventWaitLimitSubject, since, "3s", "match", "key=served"))
	if again.Code != http.StatusOK || strings.TrimSpace(again.Body.String()) != served {
		t.Fatalf("ada's next event wait answered HTTP %d %s, want HTTP 200 %s: the refused wait held no place", again.Code, again.Body, served)
	}
}

// The Legion command and the listener, each as it ships, agree on the refusal: legion events wait waits out the
// Retry-After of a caller past her limit, asks again, and is served once a place frees, with no GitHub request.
func TestEventWaitLegionWaitsOutACallersFullLimitAndAsksGitHubNothing(t *testing.T) {
	t.Parallel()
	binary := cmdtest.BuildCommand(t, cmdtest.Command{Name: "legion", Dir: "../../../daemon/cmd/legion"})
	dir := t.TempDir()
	if err := testexec.WriteFile(filepath.Join(dir, "dispatch"), []byte("#!/bin/sh\nprintf 'Authorization: Bearer fixture\\n'\n"), 0700); err != nil {
		t.Fatal(err)
	}
	gh, ghCalled := filepath.Join(dir, "gh"), filepath.Join(dir, "gh-called")
	if err := testexec.WriteFile(gh, []byte("#!/bin/sh\ntouch \"$EVENT_WAIT_GH_CALLED\"\nexit 99\n"), 0700); err != nil {
		t.Fatal(err)
	}
	client := setupPublishTestClient(t)
	mux := http.NewServeMux()
	registerV1Routes(mux, &listenerDeps{client: client, checkWaitLimits: newCheckWaitLimits(1, 8)}, "event-wait-limit-cli", logging.New("event-wait-limit-cli"))
	var mu sync.Mutex
	var asked []time.Time
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("match") == "key=served" {
			mu.Lock()
			asked = append(asked, time.Now())
			mu.Unlock()
		}
		mux.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	since := time.Now().UTC()
	served, _ := publishEventWaitFixture(t, client, eventWaitLimitSubject, `{"repo":"example/repo","key":"served"}`)
	held, endHeld := startEventWaitLimitRequest(t, mux, "", eventWaitPath(eventWaitLimitSubject, since, "40s", "match", "key=never"))
	testwait.Until(t, "the held event wait to pull", func() (string, bool) {
		return pendingEventWaitConsumer(t, client, bus.Stream, eventWaitLimitSubject)
	})

	cmd := exec.CommandContext(testwait.Context(t), binary, "events", "wait", "--subject", eventWaitLimitSubject, "--since", since.Format(time.RFC3339Nano),
		"--match", "key=served", "--deadline", "40s")
	cmd.Env = append(os.Environ(), "ENVOY_URL="+server.URL, "PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"),
		"LEGION_GH_PATH="+gh, "EVENT_WAIT_GH_CALLED="+ghCalled)
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	stderr, err := cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	refused, lines := make(chan string, 1), make(chan string, 1)
	go func() {
		var all strings.Builder
		for scanner := bufio.NewScanner(stderr); scanner.Scan(); {
			all.WriteString(scanner.Text() + "\n")
			if strings.Contains(scanner.Text(), "asking Envoy again in 10s") {
				select {
				case refused <- scanner.Text():
				default:
				}
			}
		}
		select {
		case refused <- "":
		default:
		}
		lines <- all.String()
	}()
	said := testwait.Receive(t, "Legion to be refused and say when it asks again, or to end", refused)
	endHeld()
	testwait.Receive(t, "the held event wait to end", held)
	waited := testwait.Receive(t, "Legion's stderr to close", lines)
	err = cmd.Wait()
	if said == "" {
		t.Fatalf("legion events wait ended with %v and never said it would ask Envoy again in 10s; stdout %q, stderr %q", err, &stdout, waited)
	}
	if err != nil || strings.TrimSpace(stdout.String()) != served {
		t.Fatalf("legion events wait ended with %v, stdout %q, stderr %q; want exit 0 and %s", err, &stdout, waited, served)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(asked) != 2 {
		t.Fatalf("Legion asked the listener %d times, want the refused request and the served one", len(asked))
	}
	if gap := asked[1].Sub(asked[0]); gap < checkWaitRetryAfter {
		t.Errorf("Legion asked again %s after the refusal, want at least its Retry-After of %s", gap, checkWaitRetryAfter)
	}
	if _, err := os.Stat(ghCalled); !os.IsNotExist(err) {
		t.Errorf("the wait ran the GitHub CLI, or its marker could not be read: %v", err)
	}
}

func eventWaitLimitRoutes(client *bus.Client, waits, ciCopyWaits *checkWaitLimits) http.Handler {
	mux := http.NewServeMux()
	registerV1Routes(mux, &listenerDeps{client: client, checkWaitLimits: waits, ciCopyWaitLimits: ciCopyWaits}, "event-wait-limit", logging.New("event-wait-limit"))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := withBrokerCaller(r.Context(), ciphertoken.Caller{Person: r.Header.Get(ciWaitLimitPersonHeader)})
		ctx = context.WithValue(ctx, checkWaitCredentialRefreshKey{}, func(context.Context) error { return nil })
		mux.ServeHTTP(w, r.WithContext(ctx))
	})
}

func askEventWaitLimit(routes http.Handler, person, path string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodGet, path, nil)
	request.Header.Set(ciWaitLimitPersonHeader, person)
	reply := httptest.NewRecorder()
	routes.ServeHTTP(reply, request)
	return reply
}

func startEventWaitLimitRequest(t *testing.T, routes http.Handler, person, path string) (<-chan *httptest.ResponseRecorder, func()) {
	t.Helper()
	ctx, end := context.WithCancel(testwait.Context(t))
	t.Cleanup(end)
	request := httptest.NewRequestWithContext(ctx, http.MethodGet, path, nil)
	request.Header.Set(ciWaitLimitPersonHeader, person)
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		reply := httptest.NewRecorder()
		routes.ServeHTTP(reply, request)
		done <- reply
	}()
	return done, end
}

// pendingEventWaitConsumer names an event wait's consumer of stream, whose filter is filter, that holds a pending pull.
func pendingEventWaitConsumer(t *testing.T, client *bus.Client, stream, filter string) (string, bool) {
	t.Helper()
	for info := range client.JS().ConsumersInfo(stream, nats.Context(testwait.Context(t))) {
		if info.Config.FilterSubject == filter && strings.HasPrefix(info.Name, "event-wait-") && info.NumWaiting > 0 {
			return info.Name, true
		}
	}
	return "", false
}

func eventWaitConsumers(t *testing.T, client *bus.Client, stream string) int {
	t.Helper()
	return len(eventWaitConsumerNames(t, client, stream))
}

func eventWaitConsumerNames(t *testing.T, client *bus.Client, stream string) []string {
	t.Helper()
	consumers, err := bus.ListConsumers(testwait.Context(t), client.Connection(), stream)
	if err != nil {
		t.Fatalf("list the consumers of %s: %v", stream, err)
	}
	var names []string
	for _, consumer := range consumers {
		if strings.HasPrefix(consumer.Name, "event-wait-") {
			names = append(names, consumer.Name)
		}
	}
	return names
}
