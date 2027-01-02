package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire"
)

// Not parallel: sets the command's Envoy URL, PATH, GitHub CLI and the default HTTP transport.
func TestEventsWaitWaitsOutAFullListenersRetryAfterAndAsksGitHubNothing(t *testing.T) {
	envelope := eventsWaitEnvelope(t, "github", eventsWaitSubject, `{"repo":"example/repo","number":"42"}`)
	answers := []struct {
		status int
		code   string
	}{
		{http.StatusTooManyRequests, listenerwire.CodeCheckWaitsCallerFull},
		{http.StatusServiceUnavailable, listenerwire.CodeCheckWaitsFull},
		{http.StatusOK, ""},
	}
	var mu sync.Mutex
	var asked []time.Time
	var deadlines, timeouts, credentials []string
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		n := len(asked)
		asked = append(asked, time.Now())
		deadlines = append(deadlines, r.URL.Query().Get("deadline"))
		timeouts = append(timeouts, r.URL.Query().Get("timeout"))
		credentials = append(credentials, r.Header.Get("Authorization"))
		mu.Unlock()
		if n >= len(answers) {
			t.Errorf("listener request %d, want %d", n+1, len(answers))
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		if answers[n].status == http.StatusOK {
			fmt.Fprint(w, envelope)
			return
		}
		w.Header().Set("Retry-After", "1")
		w.WriteHeader(answers[n].status)
		_ = json.NewEncoder(w).Encode(listenerwire.APIError{Code: answers[n].code, Error: "the listener holds the most check waits it serves"})
	}))
	t.Cleanup(listener.Close)
	minted, ghCalled := ghWaitRetryCommands(t)
	t.Setenv("ENVOY_URL", listener.URL)
	hosts := &ghWaitHosts{transport: http.DefaultTransport}
	http.DefaultTransport = hosts
	t.Cleanup(func() { http.DefaultTransport = hosts.transport })

	var stdout, stderr bytes.Buffer
	code := run(t.Context(), []string{"legion", "events", "wait", "--subject", eventsWaitSubject, "--since", time.Now().UTC().Format(time.RFC3339Nano),
		"--match", "number=42", "--deadline", "20s"}, &stdout, &stderr)
	if code != 0 || strings.TrimSpace(stdout.String()) != envelope || strings.Count(stderr.String(), "asking Envoy again in 1s for "+eventsWaitSubject) != 2 {
		t.Fatalf("exit %d stdout %q stderr %q, want exit 0, the envelope and two lines that ask Envoy again in 1s", code, &stdout, &stderr)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(asked) != len(answers) {
		t.Fatalf("%d listener requests, want %d", len(asked), len(answers))
	}
	for i := 1; i < len(asked); i++ {
		if gap := asked[i].Sub(asked[i-1]); gap < time.Second {
			t.Errorf("request %d came %s after the refusal before it, want at least its Retry-After of 1s", i+1, gap)
		}
		if deadlines[i] != deadlines[0] || timeouts[i] == timeouts[0] {
			t.Errorf("request %d asked deadline %q, timeout %q after the first's %q and %q: want the wait's one deadline and the time left to it", i+1, deadlines[i], timeouts[i], deadlines[0], timeouts[0])
		}
	}
	if ran, err := os.ReadFile(minted); err != nil || strings.Count(string(ran), "\n") != len(answers) {
		t.Errorf("dispatch envoy-credential ran %q (%v), want once for each of the %d requests", ran, err, len(answers))
	}
	for i := range credentials {
		if want := fmt.Sprintf("Bearer fixture-%d", i); credentials[i] != want {
			t.Errorf("request %d carried Authorization %q, want the credential minted for it, %q", i+1, credentials[i], want)
		}
	}
	listenerHost := strings.TrimPrefix(listener.URL, "http://")
	for _, host := range hosts.seen() {
		if host != listenerHost {
			t.Errorf("the wait sent a request to %s, want only the listener at %s", host, listenerHost)
		}
	}
	if _, err := os.Stat(ghCalled); !os.IsNotExist(err) {
		t.Errorf("the wait ran the GitHub CLI, or its marker could not be read: %v", err)
	}
}

// Not parallel: sets the command's Envoy URL, PATH and GitHub CLI.
func TestEventsWaitEndsAtItsDeadlineWhenEnvoysRetryAfterOutlastsIt(t *testing.T) {
	var mu sync.Mutex
	requests := 0
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requests++
		mu.Unlock()
		w.Header().Set("Retry-After", "60")
		w.WriteHeader(http.StatusTooManyRequests)
		_ = json.NewEncoder(w).Encode(listenerwire.APIError{Code: listenerwire.CodeCheckWaitsCallerFull, Error: "this token's person already holds the most check waits"})
	}))
	t.Cleanup(listener.Close)
	_, ghCalled := ghWaitRetryCommands(t)
	t.Setenv("ENVOY_URL", listener.URL)

	var stdout, stderr bytes.Buffer
	start := time.Now()
	code := run(t.Context(), []string{"legion", "events", "wait", "--subject", eventsWaitSubject, "--since", time.Now().UTC().Format(time.RFC3339Nano),
		"--match", "number=42", "--deadline", "1s"}, &stdout, &stderr)
	took := time.Since(start)
	mu.Lock()
	defer mu.Unlock()
	if code != 3 || stdout.String() != "deadline\n" || !strings.Contains(stderr.String(), "the wait ends before Envoy's Retry-After of 1m0s for "+eventsWaitSubject) ||
		requests != 1 || took < 900*time.Millisecond || took >= 30*time.Second {
		t.Fatalf("exit %d after %s, stdout %q, stderr %q, %d listener requests; want exit 3 and deadline at the 1s deadline after one request", code, took, &stdout, &stderr, requests)
	}
	if _, err := os.Stat(ghCalled); !os.IsNotExist(err) {
		t.Errorf("the wait ran the GitHub CLI, or its marker could not be read: %v", err)
	}
}

// Not parallel: sets the command's Envoy URL, PATH and GitHub CLI.
func TestEventsWaitAnswersAnUnavailableListenerBeforeTheListenerEndsItsReply(t *testing.T) {
	release := make(chan struct{})
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_ = json.NewEncoder(w).Encode(listenerwire.APIError{Code: listenerwire.CodeEventWaitUnavailable, Error: "event subscription unavailable"})
		_ = http.NewResponseController(w).Flush()
		// A wait that lost its subscription sends this answer, then deletes its consumer before the reply ends.
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(listener.Close)
	t.Cleanup(func() { close(release) })
	_, ghCalled := ghWaitRetryCommands(t)
	t.Setenv("ENVOY_URL", listener.URL)

	var stdout, stderr bytes.Buffer
	start := time.Now()
	code := run(t.Context(), []string{"legion", "events", "wait", "--subject", eventsWaitSubject, "--since", time.Now().UTC().Format(time.RFC3339Nano),
		"--match", "number=42", "--deadline", "20s"}, &stdout, &stderr)
	took := time.Since(start)
	if code != 1 || stdout.String() != "" || !strings.Contains(stderr.String(), "HTTP 503: event subscription unavailable") || took >= ghWaitRefusalRead {
		t.Fatalf("exit %d after %s, stdout %q, stderr %q; want exit 1 and the listener's 503 before the listener ends its reply, well within %s",
			code, took, &stdout, &stderr, ghWaitRefusalRead)
	}
	if _, err := os.Stat(ghCalled); !os.IsNotExist(err) {
		t.Errorf("the wait ran the GitHub CLI, or its marker could not be read: %v", err)
	}
}
