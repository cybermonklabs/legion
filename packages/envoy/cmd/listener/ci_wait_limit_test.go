//go:build testhooks

package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/testexec"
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

// The sign-in service renews a broker token's kept answer while the token waits: the renewed answer
// names another session, key, projects and projects check time (ProjectsCheckedAt), and the same
// person. The person's next wait counts against the same limit, so renewal opens no new one.
func TestCIWaitCountsARenewedTokensWaitsAgainstItsPersonsLimit(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t)
	var answers atomic.Int64
	routes := ciWaitLimitRoutesAs(client, newCheckWaitLimits(1, 8), func(*http.Request) ciphertoken.Caller {
		n := answers.Add(1)
		return ciphertoken.Caller{
			Person: "ada@example.com", Session: fmt.Sprintf("ses_renewed_%d", n), KeyThumbprint: fmt.Sprintf("key-%d", n),
			Projects: []string{fmt.Sprintf("project-%d", n)}, IssuedProjects: []string{fmt.Sprintf("project-%d", n)},
			ProjectsCheckedAt: time.Now().Add(time.Duration(n) * time.Minute).Unix(),
		}
	})
	settled := publishCIWaitFixture(t, client, ciWaitLimitSubject(43), "example/repo", 43, ciWaitLimitHead)

	first, endFirst := startCIWaitLimitRequest(t, routes, "", 42, "20s")
	testwait.Until(t, "ada's first wait to pull its settlement", func() (string, bool) {
		return pendingCIWaitConsumer(t, client, ciWaitLimitSubject(42))
	})
	renewed := askCIWaitLimit(routes, "", 43, "3s")
	requireCIWaitRefusal(t, "ada's wait with her renewed token", renewed, http.StatusTooManyRequests, listenerwire.CodeCheckWaitsCallerFull)
	if got := answers.Load(); got != 2 {
		t.Fatalf("the listener read %d broker answers, want one for each of ada's two waits", got)
	}

	endFirst()
	testwait.Receive(t, "ada's first wait to end", first)
	admitted := askCIWaitLimit(routes, "", 43, "3s")
	if admitted.Code != http.StatusOK || strings.TrimSpace(admitted.Body.String()) != settled {
		t.Fatalf("ada's renewed wait after her first ended answered HTTP %d %s, want HTTP 200 %s", admitted.Code, admitted.Body, settled)
	}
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

// The Legion command and the listener, each as it ships, agree on the refusal: the command waits
// out the Retry-After of a caller past its limit, asks again, and is served once a slot frees, with
// no GitHub request.
func TestCIWaitLegionWaitsOutACallersFullLimitAndAsksGitHubNothing(t *testing.T) {
	t.Parallel()
	binary := cmdtest.BuildCommand(t, cmdtest.Command{Name: "legion", Dir: "../../../daemon/cmd/legion"})
	dir := t.TempDir()
	if err := testexec.WriteFile(filepath.Join(dir, "dispatch"), []byte("#!/bin/sh\nprintf 'Authorization: Bearer fixture\\n'\n"), 0700); err != nil {
		t.Fatal(err)
	}
	gh, ghCalled := filepath.Join(dir, "gh"), filepath.Join(dir, "gh-called")
	if err := testexec.WriteFile(gh, []byte("#!/bin/sh\ntouch \"$WAIT_CI_GH_CALLED\"\nexit 99\n"), 0700); err != nil {
		t.Fatal(err)
	}
	client := setupPublishTestClient(t)
	// No broker token: every request here is the one caller of the listener's shared token.
	mux := http.NewServeMux()
	registerV1Routes(mux, &listenerDeps{client: client, checkWaitLimits: newCheckWaitLimits(1, 8)}, "ci-wait-limit-cli", logging.New("ci-wait-limit-cli"))
	var asked atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("pr") == "43" {
			asked.Add(1)
		}
		mux.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	settled := publishCIWaitFixture(t, client, ciWaitLimitSubject(43), "example/repo", 43, ciWaitLimitHead)
	held, endHeld := startCIWaitLimitRequest(t, mux, "", 42, "40s")
	testwait.Until(t, "the held wait to pull its settlement", func() (string, bool) {
		return pendingCIWaitConsumer(t, client, ciWaitLimitSubject(42))
	})

	cmd := exec.CommandContext(testwait.Context(t), binary, "gh", "wait-ci", "--repo", "example/repo", "--pr", "43", "--sha", ciWaitLimitHead, "--timeout", "40s")
	cmd.Env = append(os.Environ(), "ENVOY_URL="+server.URL, "PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"),
		"LEGION_GH_PATH="+gh, "WAIT_CI_GH_CALLED="+ghCalled)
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
	testwait.Receive(t, "the held wait to end", held)
	waited := testwait.Receive(t, "Legion's stderr to close", lines)
	err = cmd.Wait()
	if said == "" {
		t.Fatalf("legion gh wait-ci ended with %v and never said it would ask Envoy again in 10s; stdout %q, stderr %q", err, &stdout, waited)
	}
	if err != nil || strings.TrimSpace(stdout.String()) != settled {
		t.Fatalf("legion gh wait-ci ended with %v, stdout %q, stderr %q; want exit 0 and %s", err, &stdout, waited, settled)
	}
	if got := asked.Load(); got != 2 {
		t.Errorf("Legion asked the listener %d times, want the refused request and the served one", got)
	}
	if _, err := os.Stat(ghCalled); !os.IsNotExist(err) {
		t.Errorf("the wait ran the GitHub CLI, or its marker could not be read: %v", err)
	}
}

// ciWaitLimitPersonHeader names the person whose broker token a test request stands for.
const ciWaitLimitPersonHeader = "Test-Ci-Wait-Person"

// ciWaitLimitRoutes serves the check wait under limits, each request as the broker token of the
// person ciWaitLimitPersonHeader names, whose recheck (checkWaitCredentialRefreshKey) passes.
func ciWaitLimitRoutes(client *bus.Client, limits *checkWaitLimits) http.Handler {
	return ciWaitLimitRoutesAs(client, limits, func(r *http.Request) ciphertoken.Caller {
		return ciphertoken.Caller{Person: r.Header.Get(ciWaitLimitPersonHeader)}
	})
}

// ciWaitLimitRoutesAs serves the check wait under limits, each request as the broker token caller
// names, whose recheck (checkWaitCredentialRefreshKey) passes.
func ciWaitLimitRoutesAs(client *bus.Client, limits *checkWaitLimits, caller func(*http.Request) ciphertoken.Caller) http.Handler {
	mux := http.NewServeMux()
	registerV1Routes(mux, &listenerDeps{client: client, checkWaitLimits: limits}, "ci-wait-limit", logging.New("ci-wait-limit"))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := withBrokerCaller(r.Context(), caller(r))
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
