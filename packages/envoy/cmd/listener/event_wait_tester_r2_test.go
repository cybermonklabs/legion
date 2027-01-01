package main

// Tester round 2 (INFRA-3663 agent-event-wait): checks of the event wait through its real HTTP route and the real
// legion binary. Scratch only; not for delivery.

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/testexec"
)

type r2Result struct {
	stdout, stderr string
	code           int
	took           time.Duration
}

func (r r2Result) String() string {
	return fmt.Sprintf("exit %d after %s, stdout %q, stderr %q", r.code, r.took.Round(time.Millisecond), r.stdout, r.stderr)
}

// r2Legion runs the real legion binary with a dispatch credential stub, a gh that marks any call, and an HTTP proxy
// that counts any request off this host. Its cleanup fails the test on any GitHub CLI call or off-host request.
func r2Legion(t *testing.T) func(t *testing.T, envoyURL string, args ...string) r2Result {
	t.Helper()
	binary := cmdtest.BuildCommand(t, cmdtest.Command{Name: "legion", Dir: "../../../daemon/cmd/legion"})
	dir := t.TempDir()
	if err := testexec.WriteFile(filepath.Join(dir, "dispatch"), []byte("#!/bin/sh\nprintf 'Authorization: Bearer fixture\\n'\n"), 0700); err != nil {
		t.Fatal(err)
	}
	gh := filepath.Join(dir, "gh")
	ghCalled := filepath.Join(dir, "gh-called")
	if err := testexec.WriteFile(gh, []byte("#!/bin/sh\ntouch \"$R2_GH_CALLED\"\nexit 99\n"), 0700); err != nil {
		t.Fatal(err)
	}
	var proxied atomic.Int64
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxied.Add(1)
		w.WriteHeader(http.StatusBadGateway)
	}))
	t.Cleanup(proxy.Close)
	t.Cleanup(func() {
		if _, err := os.Stat(ghCalled); !os.IsNotExist(err) {
			t.Errorf("GITHUB: the wait ran the GitHub CLI, or its marker could not be read: %v", err)
		}
		if count := proxied.Load(); count != 0 {
			t.Errorf("GITHUB: the waits sent %d HTTP requests off this host, want 0", count)
		}
	})
	return func(t *testing.T, envoyURL string, args ...string) r2Result {
		t.Helper()
		cmd := exec.CommandContext(testwait.Context(t), binary, append([]string{"events", "wait"}, args...)...)
		cmd.Env = append(os.Environ(), "ENVOY_URL="+envoyURL, "PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"),
			"LEGION_GH_PATH="+gh, "R2_GH_CALLED="+ghCalled, "HTTP_PROXY="+proxy.URL, "HTTPS_PROXY="+proxy.URL, "NO_PROXY=")
		var out, errs bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &errs
		start := time.Now()
		err := cmd.Run()
		result := r2Result{stdout: out.String(), stderr: errs.String(), took: time.Since(start)}
		var exit *exec.ExitError
		switch {
		case err == nil:
		case errors.As(err, &exit):
			result.code = exit.ExitCode()
		default:
			t.Fatalf("run legion events wait: %v", err)
		}
		t.Logf("legion events wait %q: %s", args, result)
		return result
	}
}

func r2Args(subject string, since time.Time, deadline string, fields ...string) []string {
	args := []string{"--subject", subject, "--since", since.Format(time.RFC3339Nano), "--deadline", deadline}
	for i := 0; i+1 < len(fields); i += 2 {
		args = append(args, "--"+fields[i], fields[i+1])
	}
	return args
}

// r2Get sends the wait over a real HTTP connection to server and returns the status and body.
func r2Get(t *testing.T, server string, path string) (int, string) {
	t.Helper()
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, server+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := http.DefaultTransport.RoundTrip(request)
	if err != nil {
		t.Fatalf("GET %s: %v", path, err)
	}
	defer response.Body.Close()
	body, _ := io.ReadAll(response.Body)
	t.Logf("GET %s: HTTP %d %s", path, response.StatusCode, bytes.TrimSpace(body))
	return response.StatusCode, string(bytes.TrimSpace(body))
}

func r2RequireCopy(t *testing.T, what string, stdout string, subject string, id int) {
	t.Helper()
	envelope, err := listenerwire.DecodeEnvelope([]byte(strings.TrimSpace(stdout)))
	var payload struct {
		CheckRun struct {
			ID int `json:"id"`
		} `json:"check_run"`
	}
	if err != nil || envelope.Topic != subject || envelope.Source != "github" || json.Unmarshal([]byte(envelope.Payload), &payload) != nil || payload.CheckRun.ID != id {
		t.Errorf("%s: got %q (err %v), want the copy of check run %d under %s", what, stdout, err, id, subject)
	}
}

// A ci subject that names an event is read from ENVOY_CI_COPIES through the real route and the real binary: copies
// absent (410, exit 4), copies off with the stream present (408, exit 3), copies on under four patterns (exit 0, the
// lane subject), and the retention cases (410, exit 4).
func TestR2CIWaitThroughTheRealBinary(t *testing.T) {
	t.Parallel()
	legion := r2Legion(t)
	client := setupPublishTestClient(t)
	server := httptest.NewServer(eventWaitMux(client))
	t.Cleanup(server.Close)
	start := time.Now()

	t.Run("copy stream absent: 410 and exit 4", func(t *testing.T) {
		status, body := r2Get(t, server.URL, eventWaitPath(eventWaitCopySubject, start, "10s", "match", "check_run.name=lint"))
		if status != http.StatusGone || !strings.Contains(body, "stores no CI copies") {
			t.Errorf("HTTP %d %s, want 410", status, body)
		}
		run := legion(t, server.URL, r2Args(eventWaitCopySubject, start, "10s", "match", "check_run.name=lint")...)
		if run.code != 4 || run.stdout != "" || run.took > 5*time.Second {
			t.Errorf("%s; want exit 4 at once", run)
		}
	})

	addEventWaitCopyStreams(t, client.JS())
	before := notificationCount(t, client.JS())
	eventWaitGitHub(t, client, false)(t, 1, checkRunDelivery("lint", 10))
	t.Run("copies off, copy stream present: 408 and exit 3", func(t *testing.T) {
		status, body := r2Get(t, server.URL, eventWaitPath(eventWaitCopySubject, start, "1s", "match", "check_run.name=lint"))
		if status != http.StatusRequestTimeout {
			t.Errorf("HTTP %d %s, want 408", status, body)
		}
		run := legion(t, server.URL, r2Args(eventWaitCopySubject, start, "1s", "match", "check_run.name=lint")...)
		if run.code != 3 || run.stdout != "deadline\n" {
			t.Errorf("%s; want exit 3 and deadline", run)
		}
	})

	since := time.Now()
	deliver := eventWaitGitHub(t, client, true)
	deliver(t, 2, checkRunDelivery("lint", 20))
	deliver(t, 3, checkRunDelivery("test", 21))
	if after := notificationCount(t, client.JS()); after != before {
		t.Errorf("the notification stream went from %d to %d messages across the deliveries; want no change, so only the copy stream holds them", before, after)
	}
	for _, test := range []struct {
		subject, match string
		id             int
	}{
		{eventWaitCopySubject, "check_run.name=lint", 20},
		{"notifications.github.acme.widgets.ci.>", "check_run.name=test", 21},
		{"notifications.github.acme.widgets.ci.*.>", "check_run.name=test", 21},
		{"notifications.github.acme.widgets.ci.check_run.*", "check_run.name=lint", 20},
		{"notifications.github.*.*.ci.check_run.completed", "check_run.name=test", 21},
	} {
		t.Run("copies on: "+test.subject, func(t *testing.T) {
			status, body := r2Get(t, server.URL, eventWaitPath(test.subject, since, "5s", "match", test.match))
			if status != http.StatusOK {
				t.Errorf("HTTP %d %s, want 200", status, body)
			}
			run := legion(t, server.URL, r2Args(test.subject, since, "5s", "match", test.match)...)
			if run.code != 0 {
				t.Errorf("%s; want exit 0", run)
			}
			r2RequireCopy(t, "legion events wait", run.stdout, eventWaitCopySubject, test.id)
		})
	}

	removed := eventWaitCopyStoredAt(t, client.JS())
	dropCICopies(t, client.JS())
	t.Run("retention: every copy removed: 410 and exit 4", func(t *testing.T) {
		status, body := r2Get(t, server.URL, eventWaitPath(eventWaitCopySubject, since, "5s", "match", "check_run.name=lint"))
		if status != http.StatusGone || !strings.Contains(body, "was removed") {
			t.Errorf("HTTP %d %s, want 410", status, body)
		}
		run := legion(t, server.URL, r2Args(eventWaitCopySubject, since, "5s", "match", "check_run.name=lint")...)
		if run.code != 4 || !strings.Contains(run.stderr, "was removed") || run.took > 4*time.Second {
			t.Errorf("%s; want exit 4 at once", run)
		}
	})
	t.Run("retention: a start after the last removed copy: exit 3", func(t *testing.T) {
		run := legion(t, server.URL, r2Args(eventWaitCopySubject, removed.Add(time.Millisecond), "1s", "match", "check_run.name=lint")...)
		if run.code != 3 || run.stdout != "deadline\n" {
			t.Errorf("%s; want exit 3", run)
		}
	})
	deliver(t, 4, checkRunDelivery("lint", 30))
	oldest := eventWaitCopyStoredAt(t, client.JS())
	t.Run("retention: a start before the oldest copy held: 410 and exit 4", func(t *testing.T) {
		status, body := r2Get(t, server.URL, eventWaitPath(eventWaitCopySubject, since, "5s", "match", "check_run.name=lint"))
		if status != http.StatusGone || !strings.Contains(body, "oldest CI copy") {
			t.Errorf("HTTP %d %s, want 410", status, body)
		}
		run := legion(t, server.URL, r2Args(eventWaitCopySubject, since, "5s", "match", "check_run.name=lint")...)
		if run.code != 4 || !strings.Contains(run.stderr, "oldest CI copy") {
			t.Errorf("%s; want exit 4", run)
		}
	})
	t.Run("retention: a start exactly at the oldest copy held: exit 0", func(t *testing.T) {
		run := legion(t, server.URL, r2Args(eventWaitCopySubject, oldest, "5s", "match", "check_run.name=lint")...)
		if run.code != 0 {
			t.Errorf("%s; want exit 0", run)
		}
		r2RequireCopy(t, "legion events wait", run.stdout, eventWaitCopySubject, 30)
	})
}

// Round 2b (1d6ea2a9): a ci subject that names no copy (Envoy's own one-token lanes ci.repair and ci.receipt, ci.*,
// an event with no action) is refused: HTTP 400 from the route, and exit 2 from legion events wait, which refuses it
// before it asks Envoy. The real envelopes (contracts.GithubCIRepairEnvelope, source dispatch-repair;
// contracts.GitHubCIReceiptForCopy, source envoy) are stored, so a refusal is not a miss. Controls: ci.check_run.* and
// ci.> still reach the wait (exit 3, a request sent).
func TestR2CIRepairAndReceiptLanesWithTheirRealEnvelopes(t *testing.T) {
	t.Parallel()
	legion := r2Legion(t)
	client := setupPublishTestClient(t)
	addEventWaitCopyStreams(t, client.JS())
	var asked atomic.Int64
	mux := eventWaitMux(client)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		mux.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	since := time.Now()
	repair := contracts.GithubCIRepairEnvelope(contracts.RepairInput{
		Kind: "check_run", Repo: "acme/widgets", ObjectID: 77, HeadSHA: eventWaitCopyHead, Reason: contracts.RepairReadFailed,
		Status: 502, ReadAt: time.Now(), EventID: "r2-repair", TraceID: "r2-trace",
	})
	var body map[string]any
	if err := json.Unmarshal([]byte(checkRunDelivery("lint", 88)), &body); err != nil {
		t.Fatal(err)
	}
	receipt, err := contracts.GitHubCIReceiptForCopy(contracts.GithubEnvelopeInput{Event: "check_run", Delivery: "r2-delivery", Body: body, EventID: "r2-receipt", TraceID: "r2-trace"}, 7, 1)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range []contracts.Envelope{repair, receipt} {
		publish(t, client, item)
	}
	t.Logf("repair envelope: topic %s source %s", repair.Topic, repair.Source)
	t.Logf("receipt envelope: topic %s source %s", receipt.Topic, receipt.Source)
	for _, test := range []struct {
		name, subject, match string
		refused              bool
	}{
		{"the real repair envelope on ci.repair", contracts.GithubCIRepairSubject("acme", "widgets"), "object_id=77", true},
		{"the real receipt envelope on ci.receipt", "notifications.github.acme.widgets.ci.receipt", "kind=check_run", true},
		{"one wildcard token after ci", "notifications.github.acme.widgets.ci.*", "kind=check_run", true},
		{"an event with no action", "notifications.github.acme.widgets.ci.check_run", "kind=check_run", true},
		{"control: ci.check_run.* reaches the wait", "notifications.github.acme.widgets.ci.check_run.*", "check_run.name=none", false},
		{"control: ci.> reaches the wait", "notifications.github.acme.widgets.ci.>", "check_run.name=none", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			status, reply := r2Get(t, server.URL, eventWaitPath(test.subject, since, "1s", "match", test.match))
			before := asked.Load()
			run := legion(t, server.URL, r2Args(test.subject, since, "1s", "match", test.match)...)
			sent := asked.Load() - before
			t.Logf("HTTP %d %s; %s; requests to the listener from the binary: %d", status, reply, run, sent)
			if test.refused {
				if status != http.StatusBadRequest || !strings.Contains(reply, "ci kind") {
					t.Errorf("HTTP %d %s, want 400 naming the ci kind", status, reply)
				}
				if run.code != 2 || sent != 0 {
					t.Errorf("%s with %d requests; want exit 2 before any request", run, sent)
				}
				return
			}
			if status != http.StatusRequestTimeout || run.code != 3 || sent != 1 {
				t.Errorf("HTTP %d %s and %s with %d requests; want 408 and exit 3 after one request", status, reply, run, sent)
			}
		})
	}
}

// A listener whose NATS grant lacks the CI copy consumer's create answers a ci wait 503 event_wait_unavailable (exit
// 1): an old listener grant (the new calls removed), Dispatch's, a host user's and an edge's. The listener's own grant, as the
// auth service issues it, reads the copy.
func TestR2CIWaitThroughGrantsWithoutTheCopyConsumer(t *testing.T) {
	t.Parallel()
	legion := r2Legion(t)
	const machine = "r2-hub"
	pc, err := natsgrant.NewProtectedConsumers([]string{"INFRA"}, []string{machine})
	if err != nil {
		t.Fatal(err)
	}
	newListener := pc.Deny(natsgrant.Listener(machine, storeWords), natsgrant.SessionListenerOwner(machine))
	oldListener := natsgrant.Listener(machine, storeWords)
	oldListener.Publish = slices.DeleteFunc(slices.Clone(oldListener.Publish), func(entry string) bool {
		return strings.HasPrefix(entry, "$JS.API.CONSUMER.") && strings.Contains(entry, "."+cievidence.CopiesStream+".")
	})
	if len(oldListener.Publish) != len(natsgrant.Listener(machine, storeWords).Publish)-4 {
		t.Fatalf("UNKNOWN: removed %d entries from the listener grant, want the 4 copy wait calls", len(natsgrant.Listener(machine, storeWords).Publish)-len(oldListener.Publish))
	}
	edgeGrant, err := natsgrant.Edge(machine, []string{"INFRA"})
	if err != nil {
		t.Fatal(err)
	}
	edgeGrant = pc.Deny(edgeGrant, natsgrant.ListenerPairOwner(machine))
	config := fmt.Sprintf(`jetstream {}
authorization {
  users = [
    { user: admin, password: admin, permissions: { publish: { allow: [">"] }, subscribe: { allow: [">"] } } },
    { user: listener, password: listener, permissions: %s },
    { user: oldlistener, password: oldlistener, permissions: %s },
    { user: dispatch, password: dispatch, permissions: %s },
    { user: host, password: host, permissions: %s },
    { user: edge, password: edge, permissions: %s }
  ]
}
`, grantPermissions(newListener), grantPermissions(oldListener), grantPermissions(natsgrant.Dispatch("dispatch", storeWords)), grantPermissions(natsgrant.Host(machine)), grantPermissions(edgeGrant))
	natsServer, uri := testnats.StartConfig(t, config, []string{"-js"}, false)
	admin := setupPublishTestClientOn(t, asUser(t, uri, "admin"))
	addEventWaitCopyStreams(t, admin.JS())
	since := time.Now()
	eventWaitGitHub(t, admin, true)(t, 1, checkRunDelivery("lint", 10))
	for _, test := range []struct {
		user   string
		denied bool
	}{
		{"listener", false},
		{"oldlistener", true},
		{"dispatch", true},
		{"host", true},
		{"edge", true},
	} {
		t.Run(test.user, func(t *testing.T) {
			options := heldClient(t, bus.WithReplicas(1))
			if test.user == "edge" {
				// The edge listener's connection: its own inbox prefix and stream message reads. The route runs as a
				// central one here (no caller credential), so only the NATS grant differs.
				options = append(options, bus.WithInboxPrefix(natsgrant.EdgeInboxPrefix(machine)), bus.WithStreamMessageReads())
			}
			client, err := bus.Connect([]string{asUser(t, uri, test.user)}, options...)
			if err != nil {
				t.Fatalf("UNKNOWN: connect as %s: %v", test.user, err)
			}
			t.Cleanup(client.Close)
			server := httptest.NewServer(eventWaitMux(client))
			t.Cleanup(server.Close)
			began := time.Now()
			status, body := r2Get(t, server.URL, eventWaitPath(eventWaitCopySubject, since, "12s", "match", "check_run.name=lint"))
			took := time.Since(began)
			t.Logf("%s: HTTP %d after %s", test.user, status, took.Round(time.Millisecond))
			run := legion(t, server.URL, r2Args(eventWaitCopySubject, since, "4s", "match", "check_run.name=lint")...)
			if !test.denied {
				if status != http.StatusOK || run.code != 0 {
					t.Errorf("HTTP %d %s and %s; want 200 and exit 0", status, body, run)
				}
				r2RequireCopy(t, "legion events wait", run.stdout, eventWaitCopySubject, 10)
				return
			}
			const want = `{"code":"event_wait_unavailable","error":"event subscription unavailable"}`
			if status != http.StatusServiceUnavailable || body != want || took > 8*time.Second {
				t.Errorf("HTTP %d %s after %s; want 503 %s without waiting out the 12s deadline", status, body, took.Round(time.Millisecond), want)
			}
			if run.code != 1 {
				t.Errorf("%s; want exit 1", run)
			}
			t.Logf("%s: violations %q", test.user, r2Violations(natsServer.Log(), cievidence.CopiesStream))
		})
	}
}

func r2Violations(log, stream string) []string {
	var seen []string
	for _, line := range violations(log) {
		if strings.Contains(line, stream) {
			seen = append(seen, line)
		}
	}
	return seen
}

// Exit 2 for a refusal of the listener's real route: 400 (a start older than a day, which the CLI passes), 403 (an
// edge caller's wildcard repository and a repository outside its projects), 404 (no such route).
func TestR2RefusalsExitTwoThroughTheRealBinary(t *testing.T) {
	t.Parallel()
	legion := r2Legion(t)
	client := setupPublishTestClient(t)
	server := httptest.NewServer(eventWaitMux(client))
	t.Cleanup(server.Close)
	const subject = "notifications.github.example.repo.pr.42.comment"
	t.Run("400: a start older than a day", func(t *testing.T) {
		run := legion(t, server.URL, r2Args(subject, time.Now().Add(-25*time.Hour), "2s", "match", "key=k1")...)
		if run.code != 2 || !strings.Contains(run.stderr, "since must lie within the 24h") {
			t.Errorf("%s; want exit 2", run)
		}
	})
	t.Run("404: no such route", func(t *testing.T) {
		run := legion(t, server.URL+"/no-such-prefix", r2Args(subject, time.Now(), "2s", "match", "key=k1")...)
		if run.code != 2 || !strings.Contains(run.stderr, "HTTP 404") {
			t.Errorf("%s; want exit 2", run)
		}
	})

	rig := newEdgeRig(t)
	rig.repositories.answer("PRIV", "acme/private_repo")
	token := rig.personToken("ses_r2_refusals", "PRIV")
	edge := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The binary's request, as the broker-token caller signs it, through the edge listener's real auth and route.
		rig.handler.ServeHTTP(w, brokerTokenRequest(t, rig.caller, r.Method, r.URL.RequestURI(), token, ""))
	}))
	t.Cleanup(edge.Close)
	for _, test := range []struct {
		name, subject string
	}{
		{"403: a wildcard repository at an edge", "notifications.github.acme.*.pr.42.comment"},
		{"403: a repository outside the caller's projects at an edge", "notifications.github.acme.other_repo.pr.42.comment"},
	} {
		t.Run(test.name, func(t *testing.T) {
			run := legion(t, edge.URL, r2Args(test.subject, time.Now(), "3s", "match", "key=k1")...)
			if run.code != 2 || !strings.Contains(run.stderr, "HTTP 403") {
				t.Errorf("%s; want exit 2", run)
			}
		})
	}
	t.Run("control: the edge caller's own repository reaches the wait (exit 3, not a refusal)", func(t *testing.T) {
		run := legion(t, edge.URL, r2Args("notifications.github.acme.private_repo.pr.42.comment", time.Now(), "1s", "match", "key=k1")...)
		if run.code != 3 {
			t.Errorf("%s; want exit 3", run)
		}
	})
}

// N1: a query that holds a pair that is no URL encoding answers 400 on a real HTTP connection.
func TestR2MalformedQueryOverARealConnection(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(eventWaitMux(setupPublishTestClient(t)))
	t.Cleanup(server.Close)
	valid := url.Values{"subject": {"notifications.github.example.repo.pr.42.comment"}, "since": {time.Now().Format(time.RFC3339Nano)}, "timeout": {"1s"}}.Encode()
	address := strings.TrimPrefix(server.URL, "http://")
	for _, query := range []string{
		valid + "&contains=body%3D%zz",
		valid + "&match=%",
		"subject=notifications.github.example.repo.%zz&since=" + url.QueryEscape(time.Now().Format(time.RFC3339Nano)) + "&timeout=1s",
	} {
		t.Run(query, func(t *testing.T) {
			conn, err := net.Dial("tcp", address)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			fmt.Fprintf(conn, "GET /v1/github/events/wait?%s HTTP/1.1\r\nHost: %s\r\nConnection: close\r\n\r\n", query, address)
			response, err := http.ReadResponse(bufio.NewReader(conn), nil)
			if err != nil {
				t.Fatal(err)
			}
			defer response.Body.Close()
			body, _ := io.ReadAll(response.Body)
			t.Logf("HTTP %d %s", response.StatusCode, bytes.TrimSpace(body))
			if response.StatusCode != http.StatusBadRequest || !strings.Contains(string(body), `"error"`) {
				t.Errorf("HTTP %d %s, want 400 with an error", response.StatusCode, body)
			}
		})
	}
}

// A copy stream that was deleted and made again after the wait's start no longer holds the copies stored between the
// start and the replacement. The design refuses a start before what the stream still holds with 410 (exit 4).
func TestR2AReplacedCopyStreamRefusesAnEarlierStart(t *testing.T) {
	t.Parallel()
	legion := r2Legion(t)
	client := setupPublishTestClient(t)
	server := httptest.NewServer(eventWaitMux(client))
	t.Cleanup(server.Close)
	js := client.JS()
	addEventWaitCopyStreams(t, js)
	eventWaitGitHub(t, client, true)(t, 1, checkRunDelivery("lint", 40))
	since := eventWaitCopyStoredAt(t, js)
	t.Run("control: the copy is read before the replacement", func(t *testing.T) {
		run := legion(t, server.URL, r2Args(eventWaitCopySubject, since, "3s", "match", "check_run.id=40")...)
		if run.code != 0 {
			t.Fatalf("UNKNOWN: %s; want exit 0", run)
		}
	})
	if err := js.DeleteStream(cievidence.CopiesStream); err != nil {
		t.Fatal(err)
	}
	addCICopies(t, js, 0)
	for _, test := range []struct {
		name  string
		setup func(t *testing.T)
	}{
		{"the new stream holds nothing", func(*testing.T) {}},
		{"the new stream holds a later copy", func(t *testing.T) { eventWaitGitHub(t, client, true)(t, 2, checkRunDelivery("lint", 41)) }},
	} {
		t.Run(test.name, func(t *testing.T) {
			test.setup(t)
			info, err := js.StreamInfo(cievidence.CopiesStream)
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("stream created %s, state %+v, since %s", info.Created.Format(time.RFC3339Nano), info.State, since.Format(time.RFC3339Nano))
			status, body := r2Get(t, server.URL, eventWaitPath(eventWaitCopySubject, since, "2s", "match", "check_run.id=40"))
			if status != http.StatusGone {
				t.Errorf("HTTP %d %s; want 410: the copy stored at the start was removed with the old stream", status, body)
			}
			run := legion(t, server.URL, r2Args(eventWaitCopySubject, since, "2s", "match", "check_run.id=40")...)
			if run.code != 4 {
				t.Errorf("%s; want exit 4", run)
			}
		})
	}
}
