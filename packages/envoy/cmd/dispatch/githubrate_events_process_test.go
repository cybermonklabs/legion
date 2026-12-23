package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A Dispatch server started as main starts it, with the GitHub App's key and NATS, publishes its
// GitHub API use on the notification stream at the next whole minute: one github_rate
// message for the installation its rate reading listed, one for the App (DISPATCH_APP_ID) and one
// for its none scope, each from the server's own process, started after the test launched it and
// before the message's read, source dispatch, seq 1 with previous_read_at null, listing every
// caller kind, the installation's carrying the rate reading's own calls on it and the core window
// GitHub's answers named, and the App's carrying the rate reading's list of the App's
// installations, which the App's JWT signs. The test waits on the wall clock for those minutes, at
// most about two. At SIGTERM it stops: a request still in flight drains, the call GitHub answers
// for it then is counted in the App's messages, and only after the drain does each scope's last
// message say leaving.
func TestTheServerPublishesItsGitHubAPIUse(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	_, natsURL := testnats.Start(t)
	makeCIStateBucket(t, natsURL)
	_, js := githubRateHubAt(t, natsURL, 0)
	reset := time.Now().Add(time.Hour).Unix()
	// GitHub holds the App's installation lookup on acme/held until releaseHeld, then answers 404,
	// the one 4xx of the App's calls in this test.
	heldArrived, releaseHeld := make(chan struct{}, 1), make(chan struct{})
	github := githubtest.Serve(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		counter := func(resource string) {
			w.Header().Set("X-RateLimit-Resource", resource)
			w.Header().Set("X-RateLimit-Used", "3766")
			w.Header().Set("X-RateLimit-Limit", "15000")
			w.Header().Set("X-RateLimit-Remaining", "11234")
			w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(reset, 10))
		}
		switch {
		case r.URL.Path == "/app":
			_, _ = io.WriteString(w, `{"id":4242,"slug":"example-app"}`)
		case r.URL.Path == "/app/installations":
			if r.URL.Query().Get("page") != "1" {
				_, _ = io.WriteString(w, `[]`)
				return
			}
			_, _ = io.WriteString(w, `[{"id":101,"app_id":4242,"app_slug":"example-app","account":{"login":"acme"},"permissions":{"metadata":"read"}}]`)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/access_tokens"):
			w.WriteHeader(http.StatusCreated)
			_, _ = fmt.Fprintf(w, `{"token":"ghs_e2e_101","expires_at":%q}`, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
		case r.URL.Path == "/installation/repositories":
			counter(githubrate.Core)
			_, _ = io.WriteString(w, `{"total_count":1,"repositories":[{"full_name":"acme/widgets"}]}`)
		case r.URL.Path == "/rate_limit":
			counter(githubrate.Core)
			_, _ = fmt.Fprintf(w, `{"resources":{"core":{"limit":15000,"used":3766,"remaining":11234,"reset":%d},"graphql":{"limit":5000,"used":12,"remaining":4988,"reset":%d}}}`, reset, reset)
		case r.URL.Path == "/repos/acme/held/installation":
			select {
			case heldArrived <- struct{}{}:
			default:
			}
			select {
			case <-releaseHeld:
			case <-r.Context().Done():
				return
			}
			counter(githubrate.Core)
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"message":"Not Found"}`)
		case strings.HasPrefix(r.URL.Path, "/repos/acme/widgets/actions/workflows"):
			counter(githubrate.Core)
			_, _ = io.WriteString(w, `{"total_count":0,"workflows":[]}`)
		default:
			counter(githubrate.Core)
			_, _ = io.WriteString(w, `[]`)
		}
	}}).URL

	launched := time.Now()
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{NATSURL: natsURL, Env: githubAppEnv(t, github)})
	process.waitHealthy(t)

	want := []string{"installation/101", "app/4242", "none/dispatch"}
	callsOf := func(item storedGitHubRate, caller string) int {
		n := 0
		for _, listed := range item.payload.Callers {
			if listed.Caller == caller {
				for _, call := range listed.Calls {
					n += call.Count
				}
			}
		}
		return n
	}
	appListed := 0
	held := testwait.Until(t, "the server's first github_rate message of each scope, and an App message counting the App's installations list, on "+bus.Stream, func() (map[string]storedGitHubRate, bool) {
		info, err := js.StreamInfo(bus.Stream)
		if err != nil || info.State.Msgs == 0 {
			return nil, false
		}
		found := map[string]storedGitHubRate{}
		appListed = 0
		for _, item := range storedGitHubRates(t, js) {
			key := string(item.payload.ScopeKind) + "/" + item.payload.ScopeID
			if _, seen := found[key]; !seen {
				found[key] = item
			}
			if key == "app/4242" {
				appListed += callsOf(item, rateReadingCaller)
			}
		}
		for _, key := range want {
			if _, ok := found[key]; !ok {
				return found, false
			}
		}
		return found, appListed > 0
	})
	for _, key := range want {
		item := held[key]
		if item.envelope.Source != "dispatch" || item.payload.Program != "dispatch" || item.payload.Seq != 1 || string(item.fields["previous_read_at"]) != "null" {
			t.Errorf("%s: source %q, program %q, seq %d, previous_read_at %s; want dispatch, dispatch, 1, null", key, item.envelope.Source, item.payload.Program, item.payload.Seq, item.fields["previous_read_at"])
		}
		if !strings.HasSuffix(item.payload.Process, "/"+strconv.Itoa(process.Cmd.Process.Pid)) {
			t.Errorf("%s: process %q, want the server's own pid %d", key, item.payload.Process, process.Cmd.Process.Pid)
		}
		if started := item.payload.ProcessStartedAt; started.Before(launched) || !started.Before(item.payload.ReadAt) {
			t.Errorf("%s: process_started_at %v, want after the test launched the server at %v and before the message's read at %v", key, started, launched, item.payload.ReadAt)
		}
		if len(item.payload.Callers) < len(dispatchGitHubCallers) {
			t.Errorf("%s lists %d caller kinds, want every one of Dispatch's %d", key, len(item.payload.Callers), len(dispatchGitHubCallers))
		}
		if err := item.envelope.Validate(); err != nil {
			t.Errorf("%s: %v", key, err)
		}
	}
	installation := held["installation/101"]
	if installation.payload.Account != "acme" || len(installation.payload.Windows) == 0 || installation.payload.Windows[0].Limit != 15000 {
		t.Errorf("the installation's message: account %q, windows %+v; want acme and the core window GitHub named", installation.payload.Account, installation.payload.Windows)
	}
	if readings := callsOf(installation, rateReadingCaller); readings == 0 {
		t.Errorf("the installation's message counts no call of the rate reading's: %+v", installation.payload.Callers)
	}
	// A request in flight when the stop begins is drained, and the GitHub call it makes then is in
	// its scope's messages: the publisher stops once serving has stopped, not at the signal. The
	// App's installation lookup on acme/held (GET /api/v1/github/app-installation/{owner}/{repo})
	// waits at GitHub until the stop has begun, and for 2 s after it no App message says leaving.
	answered := make(chan error, 1)
	go func() {
		_, err := process.tryCall(http.MethodGet, "/api/v1/github/app-installation/acme/held", "", http.StatusOK)
		answered <- err
	}()
	testwait.Receive(t, "the App's installation lookup on acme/held to reach GitHub", heldArrived)
	// A clean process stop joins the rate publisher before closing NATS. Its final message for
	// every live scope says leaving, so the store can distinguish this stop from a crash.
	process.Terminate(t)
	process.awaitLog(t, logLine("dispatch: shutting down"))
	testwait.Span(t, 2*time.Second, "a publisher that stops at the signal leaves the server no state this test can wait on before it publishes: a leaving message stored within this span, with a request still draining, is that early stop")
	for _, item := range storedGitHubRates(t, js) {
		if string(item.payload.ScopeKind)+"/"+item.payload.ScopeID == "app/4242" && item.payload.Leaving {
			t.Fatalf("the App's leaving message, seq %d, was stored while a request still drained: the publisher stopped at the signal, before the drain's calls", item.payload.Seq)
		}
	}
	close(releaseHeld)
	if err := <-answered; err != nil {
		t.Fatalf("the installation lookup in flight at the stop: %v", err)
	}
	process.WaitExit(t, "the github_rate publisher's final flush")
	latest := map[string]storedGitHubRate{}
	appLookups := 0
	for _, item := range storedGitHubRates(t, js) {
		key := string(item.payload.ScopeKind) + "/" + item.payload.ScopeID
		latest[key] = item
		if key != "app/4242" {
			continue
		}
		for _, listed := range item.payload.Callers {
			for _, call := range listed.Calls {
				if call.StatusClass == "4xx" {
					appLookups += call.Count
				}
			}
		}
	}
	for _, key := range want {
		item, found := latest[key]
		if !found || !item.payload.Leaving {
			t.Errorf("%s after graceful stop: found=%t, last=%+v; want a leaving message", key, found, item.payload)
		}
	}
	if appLookups != 1 {
		t.Errorf("the App's messages count %d 4xx calls, want 1: the installation lookup GitHub answered during the drain", appLookups)
	}
}

// A server that exits 1 without serving still stops its rate publisher first: os.Exit skips main's
// deferred stop, so exitAfterIntakes stops it. The registry refuses this process, as a live peer
// does not share its signing keys, so the process exits 1 after its wait for admission (at
// quickProcessHeartbeat's pace), and its none scope's last message says leaving.
func TestAServerThatExitsOneStillLeavesItsRateScopes(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	_, natsURL := testnats.Start(t)
	makeCIStateBucket(t, natsURL)
	_, js := githubRateHubAt(t, natsURL, 0)
	if _, err := database.Pool.Exec(context.Background(), `
		insert into server_processes (instance, commit, signing_keys, heartbeat_at, owner_lock_protocol)
		values (gen_random_uuid(), 'peer0commit', '{a-fingerprint-this-process-does-not-hold}', now() + interval '1 hour', $1)`,
		store.OwnerLockProtocol); err != nil {
		t.Fatalf("add a live peer that does not share the keys of the process: %v", err)
	}
	process := startDispatchProcessWith(t, databaseURLOf(t, database), dispatchOptions{
		NATSURL:    natsURL,
		SigningKey: "a-key-the-peer-does-not-share",
		Env:        map[string]string{"DISPATCH_TEST_PROCESS_HEARTBEAT": quickProcessHeartbeat.String()},
	})
	process.waitForLog(t, 30*time.Second, registryRefusalLine)
	process.WaitExit(t, "the registry's refusal")
	if code := process.Cmd.ProcessState.ExitCode(); code != 1 {
		t.Fatalf("the refused process exited %d, want 1:\n%s", code, process.Output.String())
	}
	var last *storedGitHubRate
	for _, item := range storedGitHubRates(t, js) {
		if string(item.payload.ScopeKind)+"/"+item.payload.ScopeID == "none/dispatch" {
			last = &item
		}
	}
	if last == nil || !last.payload.Leaving {
		t.Fatalf("the none scope's last message after an exit 1 is %+v, want leaving true:\n%s", last, process.Output.String())
	}
}
